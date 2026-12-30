// Package paste pastes the clipboard into the focused window.
package paste

import (
	"context"
	"os/exec"
	"time"
)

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
}

// NewPaster creates a Paster that keeps its permission in permissionPath.
func NewPaster(permissionPath string) *Paster {
	return &Paster{permissionPath: permissionPath}
}

// Paste presses the keys. Compositors like sway let wtype do it. GNOME and
// KDE don't, and ask the user once, through the desktop portal.
func (p *Paster) Paste() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The pause lets the window take in wtype's keymap first; without it the
	// first key got lost now and then.
	if exec.CommandContext(ctx, "wtype", "-s", "100", "-M", "shift", "-k", "Insert", "-m", "shift").Run() == nil {
		return nil
	}
	return p.pasteWithPortal()
}
