package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveKeepsTranscription(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	database, err := Init()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	saved, err := database.Save("hello", "/tmp/audio.wav", 0)
	if err != nil {
		t.Fatal(err)
	}

	var text string
	row := database.conn.QueryRow("SELECT text FROM transcriptions WHERE id = ?", saved.ID)
	if err := row.Scan(&text); err != nil {
		t.Fatal(err)
	}
	if text != "hello" {
		t.Errorf("stored %q, want hello", text)
	}

	info, err := os.Stat(filepath.Join(home, ".local", "share", "voxt"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("data dir mode = %o, want 700", perm)
	}
}

func TestRecentNewestFirst(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	database, err := Init()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	for _, text := range []string{"one", "two", "three"} {
		if _, err := database.Save(text, "", 0); err != nil {
			t.Fatal(err)
		}
	}

	got, err := database.Recent(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Text != "three" || got[1].Text != "two" {
		t.Errorf("Recent(2) = %+v, want three then two", got)
	}
	if got[0].Timestamp.IsZero() {
		t.Error("timestamp not read back")
	}
}

func TestInitClosesTheFolderToOthers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "share", "voxt")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	database, err := Init()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Errorf("mode %v, %v, want 0700", info.Mode(), err)
	}
}
