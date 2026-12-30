package audio

import (
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// waitForCopy waits until the copy holds size bytes.
func waitForCopy(t *testing.T, size int64) {
	t.Helper()
	for range 100 {
		if info, err := os.Stat(expandHome(unfinishedFile)); err == nil && info.Size() == size {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the copy never got to %d bytes", size)
}

// crashed leaves what a crash after one second of sound leaves.
func crashed(t *testing.T) {
	t.Helper()
	path := expandHome(unfinishedFile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, 2*sampleRate), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCopyFollowsTheRecording(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := &Recorder{buffer: make([]int16, 1000)}
	r.unfinished = r.startCopy()
	waitForCopy(t, 2000)
	r.bufferMu.Lock()
	r.buffer = append(r.buffer, make([]int16, 500)...)
	r.bufferMu.Unlock()
	waitForCopy(t, 3000)

	r.unfinished.end()
	waitForCopy(t, 3000) // until DropCopy
	r.DropCopy()
	if _, err := os.Stat(expandHome(unfinishedFile)); !os.IsNotExist(err) {
		t.Errorf("the copy is still there after DropCopy: %v", err)
	}
}

func TestRecoverUnfinished(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := &Recorder{recordingsDir: filepath.Join(home, "recordings")}

	if path, err := r.RecoverUnfinished(); path != "" || err != nil {
		t.Fatalf("nothing to recover: got %q, %v", path, err)
	}
	crashed(t)

	// The next recording must not write over it, or remove it.
	r.unfinished = r.startCopy()
	r.unfinished.end()
	r.DropCopy()
	waitForCopy(t, 2*sampleRate)

	path, err := r.RecoverUnfinished()
	if err != nil {
		t.Fatal(err)
	}
	if length, err := Duration(path); err != nil || length != time.Second {
		t.Errorf("recovered %v, %v, want 1s", length, err)
	}
	r.DropCopy()
	if path, err := r.RecoverUnfinished(); path != "" || err != nil {
		t.Errorf("recovered it twice: %q, %v", path, err)
	}
}

func TestUnfinishedStaysWhenItCannotBeSaved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Saving in memory would work, but that is gone after a logout.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	crashed(t)
	// Both folders for recordings are files, so nothing can be saved.
	blocked := filepath.Join(home, "blocked")
	for _, path := range []string{blocked, expandHome(FallbackDir)} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := &Recorder{recordingsDir: blocked}
	if path, err := r.RecoverUnfinished(); err == nil {
		t.Errorf("expected an error, got %s", path)
	}
	waitForCopy(t, 2*sampleRate)
}

// What must be true: from the first write of the copy until the recording is
// listed, there is never a moment with nothing on disk.
func TestAlwaysSomethingOnDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	copyInterval = time.Millisecond
	defer func() { copyInterval = time.Second }()
	unfinished := expandHome(unfinishedFile)
	r := &Recorder{recordingsDir: filepath.Join(home, "recordings")}

	for i := range 40 {
		r.buffer = make([]int16, 1+rand.Intn(500000))
		wavSize := int64(wavHeaderSize + 2*len(r.buffer))
		r.recording = true
		r.stopChan, r.done = make(chan struct{}), make(chan struct{})
		r.closeOnce = sync.Once{}
		close(r.done) // no microphone here
		r.unfinished = r.startCopy()
		waitForCopy(t, 2*int64(len(r.buffer)))

		listed, watched := make(chan struct{}), make(chan bool)
		go func() {
			for {
				select {
				case <-listed:
					watched <- true
					return
				default:
				}
				// First the copy: it may go once the recording is complete.
				if _, err := os.Stat(unfinished); err == nil {
					continue
				}
				complete := false
				paths, _ := filepath.Glob(filepath.Join(home, "recordings", "*", "*.wav"))
				for _, path := range paths {
					info, err := os.Stat(path)
					complete = complete || err == nil && info.Size() == wavSize
				}
				if !complete {
					watched <- false
					return
				}
			}
		}()
		time.Sleep(time.Duration(rand.Intn(3)) * time.Millisecond)
		if _, err := r.Stop(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(unfinished); err != nil {
			t.Fatalf("recording %d: the copy went before the recording was listed", i)
		}
		r.DropCopy()
		close(listed)
		if !<-watched {
			t.Fatalf("recording %d: for a moment nothing was on disk", i)
		}
	}
}
