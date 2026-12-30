package audio

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecoverUnfinished(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := &Recorder{recordingsDir: filepath.Join(home, "recordings")}

	if path, err := r.RecoverUnfinished(); path != "" || err != nil {
		t.Fatalf("nothing to recover: got %q, %v", path, err)
	}

	// One second of sound, then the crash: no Stop.
	file := createUnfinished()
	for range 32 {
		file = writeUnfinished(file, make([]int16, 500))
	}
	if file == nil {
		t.Fatal("the copy stopped")
	}
	file.Close()

	// The next recording must not write over it.
	if again := createUnfinished(); again != nil {
		t.Fatal("wrote over a recording that was not recovered yet")
	}

	path, err := r.RecoverUnfinished()
	if err != nil {
		t.Fatal(err)
	}
	if length, err := Duration(path); err != nil || length != time.Second {
		t.Errorf("recovered %v, %v, want 1s", length, err)
	}
	if path, err := r.RecoverUnfinished(); path != "" || err != nil {
		t.Errorf("recovered it twice: %q, %v", path, err)
	}
}

func TestUnfinishedStaysWhenItCannotBeSaved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", "")
	file := writeUnfinished(createUnfinished(), make([]int16, 16000))
	file.Close()
	// Both folders for recordings are files, so nothing can be saved.
	blocked := filepath.Join(home, "blocked")
	for _, path := range []string{blocked, expandHome(FallbackDir)} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := &Recorder{recordingsDir: blocked}
	if _, err := r.RecoverUnfinished(); err == nil {
		t.Error("expected an error")
	}
	if _, err := os.Stat(expandHome(unfinishedFile)); err != nil {
		t.Errorf("the recording is lost: %v", err)
	}
}
