package paste

import (
	"os"
	"path/filepath"
	"strings"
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
	keys := string(got)
	if want := " -M shift -k Insert -m shift -p F20\n"; !strings.HasSuffix(keys, want) {
		t.Errorf("wtype got %q, want it to end in %q", keys, want)
	}
	if n := strings.Count(keys, "-p U"); n != 109 {
		t.Errorf("%d keys before Insert, want 109 for its X11 number", n)
	}
}

func TestPasteSaysWhenItCannot(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent")
	if err := NewPaster("").Paste(); err == nil {
		t.Error("expected an error without wtype and a session bus")
	}
}
