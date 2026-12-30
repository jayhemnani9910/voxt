// Package typing types text into the focused window.
package typing

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// typeTimeout is enough for a long dictation; wtype hangs with its compositor.
const typeTimeout = time.Minute

// Typer types into whatever window has the focus.
type Typer struct {
	// tokenPath is where the permission from the desktop's dialog is kept.
	tokenPath string
	// refused is set once the user said no, so the dialog doesn't come back
	// for every dictation.
	refused bool
}

// NewTyper creates a Typer that keeps its permission in tokenPath.
func NewTyper(tokenPath string) *Typer {
	return &Typer{tokenPath: tokenPath}
}

// Type types the text. Compositors like sway let wtype do it; GNOME and KDE
// don't, and ask the user once through the desktop portal.
func (t *Typer) Type(text string) error {
	text = oneLine(text)
	if text == "" {
		return nil
	}
	if _, err := exec.LookPath("wtype"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), typeTimeout)
		defer cancel()
		// The pause lets the window take in wtype's keymap; without it the
		// first character got lost now and then.
		if exec.CommandContext(ctx, "wtype", "-s", "100", "--", text).Run() == nil {
			return nil
		}
		// Half of it may be typed by now; don't type it again.
		if ctx.Err() != nil {
			return errors.New("typing took too long")
		}
	}
	return t.typeWithPortal(text)
}

// oneLine joins lines with spaces. A typed line break is the Enter key, which
// sends a chat message or runs a shell line.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
