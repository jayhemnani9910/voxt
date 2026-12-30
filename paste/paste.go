// Package paste pastes the clipboard into the focused window.
package paste

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"
)

// MaxWait is how long after the call Paste still presses the keys. Later, the
// user may have copied something else, say a password, or changed windows.
const MaxWait = 3 * time.Second

// ErrLate means the user allowed pasting, but too late for this text.
var ErrLate = errors.New("pasting is allowed now, from the next dictation on")

// Paster presses Shift+Insert for the user. Typing the text instead loses
// every letter that is not on the keyboard layout on GNOME, and a typed line
// break would send a chat message.
//
// Apps paste the clipboard on Shift+Insert and terminals paste the primary
// selection, so the text has to be in both.
type Paster struct {
	// permissionPath is where the answer to the desktop's dialog is kept.
	permissionPath string
	// refused is set once the user said no, so the dialog doesn't come back
	// for every dictation.
	refused bool
	// busy is held during a paste, which includes waiting for that dialog.
	busy sync.Mutex
}

// NewPaster creates a Paster that keeps its permission in permissionPath.
func NewPaster(permissionPath string) *Paster {
	return &Paster{permissionPath: permissionPath}
}

// wtypeArgs presses Shift+Insert. wtype numbers its keys in the order they are
// named, from 9 on, and X11 apps go by the number: 9 is Escape for them and
// Insert is 118. So 109 other keys are named first, by releasing them, which
// does nothing.
func wtypeArgs() []string {
	// The pause lets the window take in wtype's keymap first; without it the
	// first key got lost now and then.
	args := []string{"-s", "100"}
	for i := range 109 {
		args = append(args, "-p", fmt.Sprintf("U%X", 0x4E00+i))
	}
	args = append(args, "-M", "shift", "-k", "Insert", "-m", "shift")
	// GTK 3 apps and Firefox ignore the last key of a keymap.
	return append(args, "-p", "F20")
}

// Paste presses the keys. Compositors like sway let wtype do it. GNOME and
// KDE don't, and ask the user once, through the desktop portal.
func (p *Paster) Paste() error {
	if !p.busy.TryLock() {
		return errors.New("the desktop still waits for your answer in its permission dialog")
	}
	defer p.busy.Unlock()
	start := time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), MaxWait)
	defer cancel()
	if exec.CommandContext(ctx, "wtype", wtypeArgs()...).Run() == nil {
		return nil
	}
	return p.pasteWithPortal(start)
}
