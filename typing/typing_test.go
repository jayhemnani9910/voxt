package typing

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTypeGivesWtypeTheTextOnOneLine(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "typed")
	script := "#!/bin/sh\nprintf '%s|' \"$@\" > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "wtype"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")

	if err := NewTyper("").Type("-kem cho 'bhai'\n---\nHow are you\n"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-s|100|--|-kem cho 'bhai' --- How are you|"; string(got) != want {
		t.Errorf("wtype got %q, want %q", got, want)
	}
}

func TestTypeSaysWhenItCannot(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent")
	if err := NewTyper("").Type("hello"); err == nil {
		t.Error("expected an error without wtype and a session bus")
	}
}

func TestKeysym(t *testing.T) {
	for r, want := range map[rune]int32{'a': 0x61, 'é': 0xe9, 'ā': 0x01000101, '€': 0x010020ac} {
		if got := keysym(r); got != want {
			t.Errorf("keysym(%q) = %#x, want %#x", r, got, want)
		}
	}
}
