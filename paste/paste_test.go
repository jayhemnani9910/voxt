package paste

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPasteUsesWtypeWhereItWorks(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$@\" > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "wtype"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	if err := NewPaster("").Paste(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-s 100 -M shift -k Insert -m shift\n"; string(got) != want {
		t.Errorf("wtype got %q, want %q", got, want)
	}
}

func TestPasteSaysWhenItCannot(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent")
	if err := NewPaster("").Paste(); err == nil {
		t.Error("expected an error without wtype and a session bus")
	}
}
