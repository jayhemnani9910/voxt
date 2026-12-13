package clipboard

import "testing"

func TestCopyWithoutClipboardFailsCleanly(t *testing.T) {
	// Init was never called (or failed): Copy must return an error, not
	// reach the X11 library, which can panic.
	useWayland, x11Ready = false, false
	if err := Copy("hello"); err == nil {
		t.Error("expected an error without a clipboard")
	}
}
