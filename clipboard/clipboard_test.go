package clipboard

import "testing"

func TestCopyWithoutClipboardFailsCleanly(t *testing.T) {
	// No Wayland and no X11: Copy must return an error, not panic.
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("DISPLAY", "")
	if err := Copy("hello"); err == nil {
		t.Error("expected an error without a clipboard")
	}
}

func TestCopyRefusesEmptyText(t *testing.T) {
	if err := Copy(" \n"); err == nil {
		t.Error("expected an error for empty text")
	}
}
