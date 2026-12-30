package tray

import (
	"log"
	"sync"

	"fyne.io/systray"
	"github.com/godbus/dbus/v5"
)

// Labels of the menu item that toggles recording
const (
	startLabel = "Start recording"
	stopLabel  = "Stop recording"
)

// Tray manages the system tray icon and menu
type Tray struct {
	idleIcon      []byte
	recordingIcon []byte

	toggleItem   *systray.MenuItem
	settingsItem *systray.MenuItem
	quitItem     *systray.MenuItem

	onSettings func()
	onToggle   func()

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

// SetOnToggle sets the callback for the recording item in the menu
func (t *Tray) SetOnToggle(callback func()) {
	t.onToggle = callback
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

	t.mu.Lock()
	t.toggleItem = systray.AddMenuItem(startLabel, "Start or stop recording")
	t.mu.Unlock()
	t.settingsItem = systray.AddMenuItem("Settings", "Open settings")
	systray.AddSeparator()
	t.quitItem = systray.AddMenuItem("Quit", "Exit Voxt")

	// Handle menu clicks
	go func() {
		for {
			select {
			case <-t.toggleItem.ClickedCh:
				if t.onToggle != nil {
					go t.onToggle() // a slow start must not swallow the next click
				}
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

// set shows an icon, a tooltip and what the menu item would do next, unless
// the tray has already exited.
func (t *Tray) set(icon []byte, tooltip, label string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.exited {
		return
	}
	// systray panics when the session bus is gone. Dictation works without it.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Tray icon not updated: %v", r)
		}
	}()
	systray.SetIcon(icon)
	systray.SetTooltip(tooltip)
	if t.toggleItem != nil {
		t.toggleItem.SetTitle(label)
	}
}

// Quit stops the tray event loop, so Run returns. Safe from any goroutine.
func (t *Tray) Quit() {
	systray.Quit()
}

// SetIdle sets the tray to idle state (green icon)
func (t *Tray) SetIdle() {
	t.set(t.idleIcon, "Voxt - Ready", startLabel)
}

// SetTranscribing shows that a recording is being transcribed. The icon
// stays idle-colored: a new recording can start meanwhile.
func (t *Tray) SetTranscribing() {
	t.set(t.idleIcon, "Voxt - Transcribing...", startLabel)
}

// SetRecording sets the tray to recording state (red icon)
func (t *Tray) SetRecording() {
	t.set(t.recordingIcon, "Voxt - Recording...", stopLabel)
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
