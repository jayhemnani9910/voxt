package audio

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// unfinishedFile gets the sound while it is recorded, without a header. It is
// there until the recording is saved and listed (see DropCopy), so one found at
// start is from a crash or a power cut.
const unfinishedFile = "~/.local/share/voxt/unfinished.pcm"

var copyInterval = time.Second // shorter in tests

// crashCopy writes the running recording to unfinishedFile once a second. It
// has its own goroutine, so a slow disk can't hold up the microphone.
type crashCopy struct {
	stop chan struct{}
	done chan struct{}
	ours atomic.Bool // the file belongs to this recording
}

// startCopy starts the copy of the running recording.
func (r *Recorder) startCopy() *crashCopy {
	c := &crashCopy{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		// Without a copy, recording works as well.
		if err := r.writeCopy(c); err != nil {
			log.Printf("The copy in case of a crash stopped: %v", err)
		}
	}()
	return c
}

// end stops the writing. A disk that hangs is not waited for.
func (c *crashCopy) end() {
	close(c.stop)
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		log.Println("The copy in case of a crash is still being written")
	}
}

// DropCopy removes the copy of the last recording. Call it once the recording
// is saved and listed: until then the copy may be all there is.
func (r *Recorder) DropCopy() {
	if r.unfinished == nil {
		return
	}
	if r.unfinished.ours.Load() {
		if err := os.Remove(expandHome(unfinishedFile)); err != nil {
			log.Printf("Failed to remove the copy of a recording: %v", err)
		}
	}
	r.unfinished = nil
}

// writeCopy adds the new sound every second, until the copy is ended.
func (r *Recorder) writeCopy(c *crashCopy) error {
	path := expandHome(unfinishedFile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// O_EXCL: never write over one that could not be recovered yet.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	c.ours.Store(true)
	defer file.Close()

	tick := time.NewTicker(copyInterval)
	defer tick.Stop()
	written := 0
	for {
		select {
		case <-c.stop:
			return nil
		case <-tick.C:
		}
		r.bufferMu.Lock()
		select {
		case <-c.stop: // the buffer may already be the next recording's
			r.bufferMu.Unlock()
			return nil
		default:
		}
		samples := r.buffer[written:]
		r.bufferMu.Unlock()

		if err := binary.Write(file, binary.LittleEndian, samples); err != nil {
			return err
		}
		// Or a power cut takes it: Linux may wait 30 seconds.
		if err := file.Sync(); err != nil {
			return err
		}
		written += len(samples)
	}
}

// RecoverUnfinished saves what a crash left of a recording and returns its
// path, or "" if there is nothing. Call it before the first Start, and DropCopy
// after it.
func (r *Recorder) RecoverUnfinished() (string, error) {
	path := expandHome(unfinishedFile)
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) < 2*frameSize { // a crash right at the start
		return "", os.Remove(path)
	}

	samples := make([]int16, len(data)/2)
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
	}
	r.bufferMu.Lock()
	r.buffer = samples
	r.bufferMu.Unlock()
	started := info.ModTime().Add(-time.Duration(len(samples)) * time.Second / sampleRate)
	// Not in memory: the copy on disk is safer than that.
	saved, err := r.saveBuffer(started, r.diskDirs())
	if err != nil {
		return "", fmt.Errorf("%w. It stays in %s, and voxt tries again at the next start", err, path)
	}
	r.unfinished = &crashCopy{}
	r.unfinished.ours.Store(true)
	return saved, nil
}
