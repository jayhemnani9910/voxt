package main

import "testing"

func TestDesktopSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	tests := []struct{ wayland, display, want string }{
		{"wayland-1", ":0", "/run/user/1000/wayland-1"},
		{"/tmp/wl", "", "/tmp/wl"},
		{"", ":0", "/tmp/.X11-unix/X0"},
		{"", ":1.0", "/tmp/.X11-unix/X1"},
		{"", "localhost:10.0", ""}, // ssh -X
		{"", "", ""},
	}
	for _, tt := range tests {
		t.Setenv("WAYLAND_DISPLAY", tt.wayland)
		t.Setenv("DISPLAY", tt.display)
		if got := desktopSocket(); got != tt.want {
			t.Errorf("WAYLAND_DISPLAY=%q DISPLAY=%q: got %q, want %q", tt.wayland, tt.display, got, tt.want)
		}
	}
}
