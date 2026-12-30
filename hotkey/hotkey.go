package hotkey

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// evdev constants for input event handling
const (
	// Event types
	EV_KEY = 0x01

	// Key states
	KEY_RELEASE = 0
	KEY_PRESS   = 1
	KEY_REPEAT  = 2

	// Max key code (KEY_MAX in Linux)
	KEY_MAX = 0x2ff

	// ioctl constants
	// EVIOCGBIT(ev, len) = _IOC(_IOC_READ, 'E', 0x20 + ev, len)
	// _IOC_READ = 2, 'E' = 0x45
	// For EV_KEY (1): nr = 0x20 + 1 = 0x21
	// Size = 96 bytes (enough for KEY_MAX)
	EVIOCGBIT_EV_KEY = 0x80604521 // _IOC(2, 'E', 0x21, 96)

	// Debounce interval to prevent rapid repeated triggers
	debounceInterval = 300 * time.Millisecond

	// How often to look for keyboards that were plugged in or woke up
	rescanInterval = 2 * time.Second
)

// inputEvent represents a Linux input event structure
type inputEvent struct {
	Time  syscall.Timeval
	Type  uint16
	Code  uint16
	Value int32
}

// HotkeyListener manages global hotkey listening using evdev
type HotkeyListener struct {
	keyCode     uint16
	callback    func()
	stopCh      chan struct{}
	wg          sync.WaitGroup
	mu          sync.Mutex
	running     bool
	lastPress   time.Time
	lastPressMu sync.Mutex

	inputDir   string
	isKeyboard func(*os.File, uint16) bool
	rescan     time.Duration
	// seen holds the inode of each device node already looked at, so a scan
	// opens only new ones. Only scan uses it.
	seen map[string]uint64

	// Modifiers held, per device. Checked across all devices: Ctrl on one
	// keyboard and F9 on another (or on a separate hotkey device) is still
	// a combo.
	mods   map[*os.File]map[uint16]bool
	modsMu sync.Mutex
}

// modifierKeys are Ctrl, Shift, Alt and Super, left and right. F9 pressed
// with one of them held is someone else's shortcut (an IDE's Ctrl+F9).
var modifierKeys = map[uint16]bool{
	29: true, 97: true, // Ctrl
	42: true, 54: true, // Shift
	56: true, 100: true, // Alt
	125: true, 126: true, // Super
}

// keyNameToCode maps key names to their evdev codes
var keyNameToCode = map[string]uint16{
	"F1":  59,
	"F2":  60,
	"F3":  61,
	"F4":  62,
	"F5":  63,
	"F6":  64,
	"F7":  65,
	"F8":  66,
	"F9":  67,
	"F10": 68,
	"F11": 87,
	"F12": 88,

	// Keys that few apps use themselves: the app in front gets the key too.
	"SCROLLLOCK": 70,
	"INSERT":     110,
	"PAUSE":      119,
}

// NewHotkeyListener creates a new hotkey listener for the specified key
func NewHotkeyListener(keyName string, callback func()) (*HotkeyListener, error) {
	if callback == nil {
		return nil, errors.New("callback cannot be nil")
	}

	keyCode, ok := keyNameToCode[strings.ToUpper(keyName)]
	if !ok {
		return nil, fmt.Errorf("unsupported key: %s (supported keys: F1-F12, Pause, ScrollLock, Insert)", keyName)
	}

	return &HotkeyListener{
		keyCode:  keyCode,
		callback: callback,
		stopCh:   make(chan struct{}),

		inputDir:   "/dev/input",
		isKeyboard: isKeyboardDevice,
		rescan:     rescanInterval,
		seen:       map[string]uint64{},
	}, nil
}

// Start begins listening for the hotkey. An error means no keyboard could be
// used yet; the listener keeps looking for one until Stop.
func (h *HotkeyListener) Start() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.running {
		return errors.New("hotkey listener is already running")
	}
	h.running = true
	h.stopCh = make(chan struct{})

	err := h.scan()

	// A keyboard that is unplugged, or a Bluetooth one that sleeps, comes
	// back as a new device.
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		ticker := time.NewTicker(h.rescan)
		defer ticker.Stop()
		for {
			select {
			case <-h.stopCh:
				return
			case <-ticker.C:
				h.scan()
			}
		}
	}()

	return err
}

// Stop stops listening for the hotkey
func (h *HotkeyListener) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()

	if !h.running {
		return
	}

	h.running = false
	close(h.stopCh)
	h.wg.Wait()
}

// scan starts listening on every keyboard it has not seen before. It returns
// an error if there is no keyboard it can read.
func (h *HotkeyListener) scan() error {
	entries, err := os.ReadDir(h.inputDir)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", h.inputDir, err)
	}

	present := map[string]uint64{}
	found, denied := false, false

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "event") {
			continue
		}
		devicePath := filepath.Join(h.inputDir, entry.Name())

		// The same name with another inode is another device.
		var stat syscall.Stat_t
		if err := syscall.Stat(devicePath, &stat); err != nil {
			continue
		}
		if ino, ok := h.seen[devicePath]; ok && ino == stat.Ino {
			present[devicePath] = ino
			continue
		}

		device, err := os.Open(devicePath)
		if err != nil {
			// Not marked as seen: a new node gets its permissions a moment
			// after it appears.
			denied = denied || os.IsPermission(err)
			continue
		}
		present[devicePath] = stat.Ino

		if !h.isKeyboard(device, h.keyCode) {
			device.Close()
			continue
		}
		found = true
		h.wg.Add(1)
		go func() {
			h.listenDevice(device)
			device.Close()
		}()
	}
	h.seen = present

	switch {
	case found:
		return nil
	case denied:
		return errors.New("no permission to read the keyboard. Run: sudo usermod -a -G input $USER, then log out and back in, or restart the computer")
	default:
		return errors.New("no keyboard found yet")
	}
}

// isKeyboardDevice checks if a device supports the specified key
func isKeyboardDevice(file *os.File, keyCode uint16) bool {
	if file == nil {
		return false
	}

	// Buffer to hold key bits (96 bytes = 768 bits, enough for KEY_MAX)
	var keyBits [96]byte

	// SyscallConn, not Fd(): Fd() switches the file to blocking mode, and then
	// the read deadline in listenDevice never fires, so Stop() hung on quit.
	rawConn, err := file.SyscallConn()
	if err != nil {
		return false
	}
	var errno syscall.Errno
	if err := rawConn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(
			syscall.SYS_IOCTL,
			fd,
			uintptr(EVIOCGBIT_EV_KEY),
			uintptr(unsafe.Pointer(&keyBits[0])),
		)
	}); err != nil || errno != 0 {
		return false
	}

	// Check if the key bit is set
	byteIndex := keyCode / 8
	bitIndex := keyCode % 8

	if int(byteIndex) >= len(keyBits) {
		return false
	}

	return (keyBits[byteIndex] & (1 << bitIndex)) != 0
}

// listenDevice listens for events on a specific device
func (h *HotkeyListener) listenDevice(device *os.File) {
	defer h.wg.Done()

	eventSize := int(unsafe.Sizeof(inputEvent{}))
	buffer := make([]byte, eventSize)
	// An unplugged keyboard must not leave a modifier stuck down.
	defer h.dropMods(device)

	for {
		select {
		case <-h.stopCh:
			return
		default:
			device.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, err := device.Read(buffer)
			if err != nil {
				if os.IsTimeout(err) {
					continue
				}
				select {
				case <-h.stopCh:
					return
				default:
					log.Printf("error reading from device %s: %v", device.Name(), err)
					return
				}
			}

			if n != eventSize {
				continue
			}

			// Parse the event
			event := (*inputEvent)(unsafe.Pointer(&buffer[0]))

			if event.Type == EV_KEY && modifierKeys[event.Code] {
				h.setMod(device, event.Code, event.Value != KEY_RELEASE)
				continue
			}

			// Check if this is our key being pressed on its own
			if event.Type == EV_KEY && event.Code == h.keyCode && event.Value == KEY_PRESS && !h.anyModHeld() {
				// Debounce: ignore if pressed too recently
				h.lastPressMu.Lock()
				if time.Since(h.lastPress) < debounceInterval {
					h.lastPressMu.Unlock()
					continue
				}
				h.lastPress = time.Now()
				h.lastPressMu.Unlock()

				// Call the callback in a goroutine to avoid blocking
				go func() {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("hotkey callback panic: %v", r)
						}
					}()
					h.callback()
				}()
			}
		}
	}
}

func (h *HotkeyListener) setMod(device *os.File, code uint16, down bool) {
	h.modsMu.Lock()
	defer h.modsMu.Unlock()
	if h.mods == nil {
		h.mods = map[*os.File]map[uint16]bool{}
	}
	if h.mods[device] == nil {
		h.mods[device] = map[uint16]bool{}
	}
	if down {
		h.mods[device][code] = true
	} else {
		delete(h.mods[device], code)
	}
}

func (h *HotkeyListener) anyModHeld() bool {
	h.modsMu.Lock()
	defer h.modsMu.Unlock()
	for _, held := range h.mods {
		if len(held) > 0 {
			return true
		}
	}
	return false
}

func (h *HotkeyListener) dropMods(device *os.File) {
	h.modsMu.Lock()
	defer h.modsMu.Unlock()
	delete(h.mods, device)
}
