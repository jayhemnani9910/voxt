package clipboard

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.design/x/clipboard"
)

// Copy writes the given text to the system clipboard. voxt has to keep
// running for the text to stay there.
// Returns an error if the text is empty or whitespace only.
func Copy(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("cannot copy empty text to clipboard")
	}

	// Speaks Wayland or X11 itself, whichever the desktop has. GNOME offers
	// no clipboard access to background apps on Wayland, so it goes through
	// XWayland there. wl-copy instead takes the focus on GNOME, and hangs
	// when it can't get it.
	if err := clipboard.Init(); err != nil {
		return fmt.Errorf("no clipboard available: %w", err)
	}
	if _, err := clipboard.Write(context.Background(), clipboard.FmtText, []byte(text)); err != nil {
		return fmt.Errorf("clipboard write failed: %w", err)
	}
	return nil
}
