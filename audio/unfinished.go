package audio

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

// unfinishedFile gets the sound while it is recorded, without a header. It is
// only there during a recording, so one found at start is from a crash or a
// power cut.
const unfinishedFile = "~/.local/share/voxt/unfinished.pcm"

// createUnfinished starts the copy of a recording. Without one, recording
// works as well, so nil is fine.
func createUnfinished() *os.File {
	path := expandHome(unfinishedFile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		log.Printf("No copy in case of a crash: %v", err)
		return nil
	}
	// O_EXCL: never write over one that could not be recovered yet.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		log.Printf("No copy in case of a crash: %v", err)
		return nil
	}
	return file
}

// writeUnfinished adds sound to the copy and returns it, or nil if the copy
// can't go on, for example on a full disk.
func writeUnfinished(file *os.File, samples []int16) *os.File {
	if file == nil {
		return nil
	}
	if err := binary.Write(file, binary.LittleEndian, samples); err != nil {
		log.Printf("The copy in case of a crash stopped: %v", err)
		removeUnfinished(file)
		return nil
	}
	return file
}

// removeUnfinished ends the copy.
func removeUnfinished(file *os.File) {
	if file == nil {
		return
	}
	file.Close()
	if err := os.Remove(file.Name()); err != nil {
		log.Printf("Failed to remove the copy of a recording: %v", err)
	}
}

// RecoverUnfinished saves what a crash left of a recording and returns its
// path, or "" if there is nothing. Call it before the first Start.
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
	saved, err := r.saveBuffer(started)
	if err != nil {
		return "", fmt.Errorf("failed to save it: %w", err)
	}
	return saved, os.Remove(path)
}
