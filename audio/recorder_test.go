package audio

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveWAVHeader(t *testing.T) {
	r := &Recorder{buffer: []int16{1, -1, 2, -2}}
	path := filepath.Join(t.TempDir(), "out.wav")

	if err := r.saveWAV(path); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 44+8 {
		t.Fatalf("file is %d bytes, want 52", len(data))
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" || string(data[36:40]) != "data" {
		t.Errorf("bad WAV markers: %q", data[:44])
	}
	if got := binary.LittleEndian.Uint32(data[24:28]); got != sampleRate {
		t.Errorf("sample rate = %d, want %d", got, sampleRate)
	}
	if got := binary.LittleEndian.Uint32(data[40:44]); got != 8 {
		t.Errorf("data size = %d, want 8", got)
	}
}

func TestSaveFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	blocked := filepath.Join(home, "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := &Recorder{
		recordingsDir: filepath.Join(blocked, "rec"), // a folder can't be made here
		buffer:        []int16{1, 2, 3},
		recording:     true,
		done:          make(chan struct{}),
		stopChan:      make(chan struct{}),
	}
	close(r.done)

	if err := r.CheckDir(); err == nil {
		t.Error("CheckDir should complain")
	}
	path, err := r.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, expandHome(FallbackDir)) {
		t.Errorf("saved as %s, want it under %s", path, FallbackDir)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

func TestDuration(t *testing.T) {
	r := &Recorder{buffer: make([]int16, sampleRate*3/2)}
	path := filepath.Join(t.TempDir(), "out.wav")
	if err := r.saveWAV(path); err != nil {
		t.Fatal(err)
	}
	got, err := Duration(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1500*time.Millisecond {
		t.Errorf("Duration = %v, want 1.5s", got)
	}

	for _, size := range []int64{0, 10, wavHeaderSize} {
		if got := durationOfSize(size); got != 0 {
			t.Errorf("durationOfSize(%d) = %v, want 0", size, got)
		}
	}
	// The 10 minute cap must not overflow.
	if got := durationOfSize(wavHeaderSize + maxBufferSize*2); got != 10*time.Minute {
		t.Errorf("full recording = %v, want 10m", got)
	}
}

func TestSaveKeepsItInMemoryWhenTheDiskIsFull(t *testing.T) {
	home, memory := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", memory)
	blocked := filepath.Join(home, "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Neither ~/recordings nor voxt's own folder can be made.
	if err := os.WriteFile(filepath.Join(home, ".local"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := &Recorder{
		recordingsDir: filepath.Join(blocked, "rec"),
		buffer:        []int16{1, 2, 3},
		recording:     true,
		done:          make(chan struct{}),
		stopChan:      make(chan struct{}),
	}
	close(r.done)

	path, err := r.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, memory) {
		t.Errorf("saved as %s, want it under %s", path, memory)
	}
}
