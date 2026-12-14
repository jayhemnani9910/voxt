package tray

import (
	"log"
	"sync"

	"fyne.io/systray"
	"github.com/godbus/dbus/v5"
)

// Tray manages the system tray icon and menu
type Tray struct {
	idleIcon      []byte
	recordingIcon []byte

	settingsItem *systray.MenuItem
	quitItem     *systray.MenuItem

	onSettings func()

	done chan struct{}

	// systray closes its DBus connection after onExit, and setting an icon
	// after that panics. A transcription finishing during quit does that.
	mu     sync.Mutex
	exited bool
}

// NewTray creates a new system tray manager
func NewTray(idleIcon, recordingIcon []byte) *Tray {
	return &Tray{
		idleIcon:      idleIcon,
		recordingIcon: recordingIcon,
		done:          make(chan struct{}),
	}
}

// SetOnSettings sets the callback for when Settings is clicked
func (t *Tray) SetOnSettings(callback func()) {
	if callback == nil {
		return
	}
	t.onSettings = callback
}

// Run starts the system tray event loop (blocking)
func (t *Tray) Run(onReady func()) {
	// With no session bus, systray closes a nil connection on quit and
	// panics. Recover, so the caller's cleanup still runs.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("tray: %v", r)
		}
	}()
	systray.Run(func() {
		t.onReady()
		if onReady != nil {
			onReady()
		}
	}, t.onExit)
}

// onReady is called when the tray is ready
func (t *Tray) onReady() {
	systray.SetIcon(t.idleIcon)
	// The title is the tray item's Id; empty gives a new Id every run and
	// the desktop forgets the user's show/hide choice.
	systray.SetTitle("Voxt")
	systray.SetTooltip("Voxt - Ready")

	t.settingsItem = systray.AddMenuItem("Settings", "Open settings")
	systray.AddSeparator()
	t.quitItem = systray.AddMenuItem("Quit", "Exit Voxt")

	// Handle menu clicks
	go func() {
		for {
			select {
			case <-t.settingsItem.ClickedCh:
				if t.onSettings != nil {
					t.onSettings()
				}
			case <-t.quitItem.ClickedCh:
				systray.Quit()
				return
			case <-t.done:
				return
			}
		}
	}()
}

// onExit is called when the tray is exiting
func (t *Tray) onExit() {
	t.mu.Lock()
	t.exited = true
	t.mu.Unlock()
	close(t.done)
}

// set shows an icon and tooltip, unless the tray has already exited.
func (t *Tray) set(icon []byte, tooltip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.exited {
		return
	}
	systray.SetIcon(icon)
	systray.SetTooltip(tooltip)
}

// Quit stops the tray event loop, so Run returns. Safe from any goroutine.
func (t *Tray) Quit() {
	systray.Quit()
}

// SetIdle sets the tray to idle state (green icon)
func (t *Tray) SetIdle() {
	t.set(t.idleIcon, "Voxt - Ready")
}

// SetTranscribing shows that a recording is being transcribed. The icon
// stays idle-colored; the tooltip says why the hotkey does nothing yet.
func (t *Tray) SetTranscribing() {
	t.set(t.idleIcon, "Voxt - Transcribing...")
}

// SetRecording sets the tray to recording state (red icon)
func (t *Tray) SetRecording() {
	t.set(t.recordingIcon, "Voxt - Recording...")
}

// HostAvailable reports whether a tray host is listening on the session bus.
// Stock GNOME has none, and then the icon silently never shows up.
func HostAvailable() (bool, error) {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return false, err
	}
	defer conn.Close()
	if err := conn.Auth(nil); err != nil {
		return false, err
	}
	if err := conn.Hello(); err != nil {
		return false, err
	}
	var hasOwner bool
	err = conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.kde.StatusNotifierWatcher").Store(&hasOwner)
	return hasOwner, err
}
