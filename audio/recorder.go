package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gordonklaus/portaudio"
)

const (
	sampleRate    = 16000 // 16kHz for Groq API
	channels      = 1     // Mono
	bitsPerSample = 16    // 16-bit
	frameSize     = 512   // Number of frames per buffer

	// Max recording duration: 10 minutes (prevents OOM)
	maxBufferSize = sampleRate * 60 * 10 // ~19MB max

	// A working mic sends something all the time, also in a silent room. A
	// Bluetooth headset can take a few seconds for its first sound.
	maxSilentTime = 5 * time.Second
)

// Global PortAudio initialization (singleton pattern)
var (
	paInitOnce sync.Once
	paTermOnce sync.Once
	paInitErr  error
)

// ErrMaxDuration ends a recording at the 10 minute cap. What was recorded is
// kept: call Stop to save it.
var ErrMaxDuration = errors.New("max recording duration reached (10 minutes)")

// Recorder handles audio recording using PortAudio
type Recorder struct {
	recordingsDir string
	stream        *portaudio.Stream
	recording     bool
	buffer        []int16
	unfinished    *crashCopy // copy of buffer on disk
	done          chan struct{}
	recordingMu   sync.Mutex // protects recording flag
	bufferMu      sync.Mutex // protects buffer
	stopChan      chan struct{}
	closeOnce     sync.Once  // prevents double-close panic on stopChan
	ErrChan       chan error // reports recording errors to caller
}

// initPortAudio initializes PortAudio exactly once
func initPortAudio() error {
	paInitOnce.Do(func() {
		paInitErr = portaudio.Initialize()
	})
	return paInitErr
}

// NewRecorder creates a new audio recorder
// recordingsDir: base directory where recordings will be saved (e.g., "~/recordings")
func NewRecorder(recordingsDir string) (*Recorder, error) {
	// Absolute, because voxt transcribe runs in another folder.
	recordingsDir, err := filepath.Abs(expandHome(recordingsDir))
	if err != nil {
		return nil, err
	}

	// Initialize PortAudio (singleton - safe to call multiple times)
	if err := initPortAudio(); err != nil {
		return nil, fmt.Errorf("failed to initialize portaudio: %w", err)
	}

	return &Recorder{
		recordingsDir: recordingsDir,
		buffer:        make([]int16, 0),
		done:          make(chan struct{}),
		ErrChan:       make(chan error, 1), // buffered to prevent blocking
	}, nil
}

// expandHome expands ~ to the user's home directory
func expandHome(path string) string {
	if len(path) == 0 || path[0] != '~' {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if len(path) == 1 {
		return home
	}
	if path[1] == '/' {
		return filepath.Join(home, path[2:])
	}
	return path
}

// Start begins recording audio
func (r *Recorder) Start() error {
	r.recordingMu.Lock()
	if r.recording {
		r.recordingMu.Unlock()
		return fmt.Errorf("already recording")
	}
	r.recording = true
	r.recordingMu.Unlock()

	// Reset buffer for new recording
	r.bufferMu.Lock()
	r.buffer = make([]int16, 0)
	r.bufferMu.Unlock()

	r.done = make(chan struct{})
	r.stopChan = make(chan struct{})
	r.closeOnce = sync.Once{} // reset for new recording

	// Open default input device
	inputBuffer := make([]int16, frameSize)

	stream, err := openStream(inputBuffer)
	if err != nil {
		// PortAudio lists the devices only when it starts. A mic plugged in
		// or a sound server started since then needs a fresh list.
		log.Printf("No audio stream (%v), looking for devices again", err)
		portaudio.Terminate()
		if err = portaudio.Initialize(); err == nil {
			stream, err = openStream(inputBuffer)
		}
	}
	if err != nil {
		r.recordingMu.Lock()
		r.recording = false
		r.recordingMu.Unlock()
		return fmt.Errorf("failed to open audio stream: %w", err)
	}

	// Start the stream
	if err := stream.Start(); err != nil {
		stream.Close()
		r.recordingMu.Lock()
		r.recording = false
		r.recordingMu.Unlock()
		return fmt.Errorf("failed to start audio stream: %w", err)
	}

	// Only assign r.stream AFTER successful stream.Start()
	r.stream = stream

	r.unfinished = r.startCopy()

	// Start recording in a goroutine
	go r.record(inputBuffer)

	return nil
}

// openStream opens the default microphone.
func openStream(inputBuffer []int16) (*portaudio.Stream, error) {
	return portaudio.OpenDefaultStream(
		channels, // input channels
		0,        // output channels (we're only recording)
		float64(sampleRate),
		frameSize,
		inputBuffer,
	)
}

// record continuously reads from the audio stream
func (r *Recorder) record(inputBuffer []int16) {
	defer close(r.done)
	lastSound := time.Now()
	for {
		select {
		case <-r.stopChan:
			return
		default:
			// Only read what is there. PipeWire reports no error when the mic
			// goes away, so Read would wait forever, and closing the stream
			// under it crashes voxt.
			available, err := r.stream.AvailableToRead()
			if err == nil && available < frameSize {
				if time.Since(lastSound) < maxSilentTime {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				err = fmt.Errorf("nothing from the microphone for %v", maxSilentTime)
			}
			lastSound = time.Now()
			if err == nil {
				err = r.stream.Read()
			}
			if err == portaudio.InputOverflowed {
				// A short stall dropped some samples, but the buffer still
				// holds fresh audio. Ending the recording here lost the rest
				// of what the user said.
				log.Println("Audio input overflowed, some samples dropped")
				err = nil
			}
			if err != nil {
				// Report error to caller instead of silent exit
				select {
				case r.ErrChan <- fmt.Errorf("audio device error: %w", err):
				default:
					// Channel full, log instead
					log.Printf("Audio device error: %v", err)
				}
				return
			}
			r.bufferMu.Lock()
			// Check buffer size limit to prevent OOM
			if len(r.buffer) >= maxBufferSize {
				r.bufferMu.Unlock()
				select {
				case r.ErrChan <- ErrMaxDuration:
				default:
				}
				return
			}
			r.buffer = append(r.buffer, inputBuffer...)
			r.bufferMu.Unlock()
		}
	}
}

// Stop stops recording and saves the audio to a WAV file
// Returns the path to the saved file. Call DropCopy once it is listed.
func (r *Recorder) Stop() (string, error) {
	r.recordingMu.Lock()
	if !r.recording {
		r.recordingMu.Unlock()
		return "", fmt.Errorf("not currently recording")
	}
	r.recording = false
	r.recordingMu.Unlock()

	// Signal goroutine to stop (use sync.Once to prevent double-close panic)
	r.closeOnce.Do(func() {
		close(r.stopChan)
	})

	// Wait for recording goroutine to finish with timeout
	select {
	case <-r.done:
		// Normal completion
	case <-time.After(5 * time.Second):
		log.Println("Warning: recording goroutine timed out")
	}

	// Stop and close the stream. Errors here are only logged: after a device
	// error (say, a USB mic pulled out) they are expected, and returning
	// early threw away everything already captured.
	if r.stream != nil {
		if err := r.stream.Stop(); err != nil {
			log.Printf("Failed to stop audio stream: %v", err)
		}
		if err := r.stream.Close(); err != nil {
			log.Printf("Failed to close audio stream: %v", err)
		}
		r.stream = nil // clear reference
	}

	if r.unfinished != nil {
		r.unfinished.end()
	}
	now := time.Now()
	path, err := r.saveBuffer(now, r.diskDirs())
	if err == nil {
		return path, nil
	}

	// Say, a full disk, which may need the room of the copy. Don't lose what
	// the user said: the last folder is in memory, enough to get the text.
	r.DropCopy()
	dirs := r.diskDirs()
	if dir := memoryDir(); dir != "" {
		dirs = append(dirs, dir)
	}
	return r.saveBuffer(now, dirs)
}

// diskDirs are the folders for recordings, best first.
func (r *Recorder) diskDirs() []string {
	return []string{r.recordingsDir, expandHome(FallbackDir)}
}

// saveBuffer writes the recorded audio to a file named after the given time,
// in the first of the folders that works.
func (r *Recorder) saveBuffer(now time.Time, dirs []string) (string, error) {
	// Check for empty buffer before saving WAV
	r.bufferMu.Lock()
	bufferLen := len(r.buffer)
	r.bufferMu.Unlock()

	if bufferLen == 0 {
		return "", fmt.Errorf("no audio data recorded")
	}

	// Check for WAV format overflow (uint32 limit)
	if int64(bufferLen)*2 > math.MaxUint32-36 {
		return "", fmt.Errorf("recording too large for WAV format")
	}

	// Generate file path: ~/recordings/YYYY-MM-DD/audio_HHMMSS.mmm.wav
	// Milliseconds, so a quick second recording can't replace the first.
	name := filepath.Join(now.Format("2006-01-02"), "audio_"+now.Format("150405.000")+".wav")
	var firstErr error
	for _, dir := range dirs {
		filePath, err := r.save(dir, name)
		if err == nil {
			return filePath, nil
		}
		log.Printf("Saving in %s failed: %v", dir, err)
		if firstErr == nil {
			firstErr = err
		}
	}
	return "", firstErr
}

// FallbackDir takes recordings when the configured folder can't. It is voxt's
// own, so it works when ~/recordings is the one that is broken.
const FallbackDir = "~/.local/share/voxt/recordings"

// memoryDir is a folder that is gone after logout, or "" without one.
func memoryDir() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "voxt-recordings")
}

// InMemory reports whether a recording will be gone after logout.
func InMemory(path string) bool {
	dir := memoryDir()
	return dir != "" && strings.HasPrefix(path, dir+"/")
}

// save writes the recording to dir/name and returns its path.
func (r *Recorder) save(dir, name string) (string, error) {
	filePath := filepath.Join(dir, name)

	// Owner-only: recordings are the user's voice.
	if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
		return "", fmt.Errorf("failed to create recordings directory: %w", err)
	}
	if err := r.saveWAV(filePath); err != nil {
		// Clean up partial file on error
		os.Remove(filePath)
		return "", fmt.Errorf("failed to save WAV file: %w", err)
	}
	return filePath, nil
}

// CheckDir reports why recordings can't be saved in the configured folder.
func (r *Recorder) CheckDir() error {
	if err := os.MkdirAll(r.recordingsDir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(r.recordingsDir, ".voxt-*")
	if err != nil {
		return err
	}
	file.Close()
	return os.Remove(file.Name())
}

// saveWAV writes the recorded audio data to a WAV file with proper RIFF header
func (r *Recorder) saveWAV(filePath string) error {
	file, err := os.OpenFile(filePath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer file.Close()

	r.bufferMu.Lock()
	defer r.bufferMu.Unlock()

	// Calculate sizes
	dataSize := uint32(len(r.buffer) * 2) // 2 bytes per sample (16-bit)
	fileSize := dataSize + 36             // 36 bytes for WAV header

	// Write RIFF header
	if _, err := file.WriteString("RIFF"); err != nil {
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, fileSize); err != nil {
		return err
	}
	if _, err := file.WriteString("WAVE"); err != nil {
		return err
	}

	// Write fmt chunk
	if _, err := file.WriteString("fmt "); err != nil {
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint32(16)); err != nil { // fmt chunk size
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint16(1)); err != nil { // audio format (1 = PCM)
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint16(channels)); err != nil { // number of channels
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint32(sampleRate)); err != nil { // sample rate
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint32(sampleRate*channels*bitsPerSample/8)); err != nil { // byte rate
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint16(channels*bitsPerSample/8)); err != nil { // block align
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint16(bitsPerSample)); err != nil { // bits per sample
		return err
	}

	// Write data chunk
	if _, err := file.WriteString("data"); err != nil {
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, dataSize); err != nil {
		return err
	}

	// Write audio data in one call: one write per sample took seconds for a
	// long recording, all of it after the user pressed stop.
	if err := binary.Write(file, binary.LittleEndian, r.buffer); err != nil {
		return err
	}
	return file.Sync() // the only copy, and a power cut can come
}

// wavHeaderSize is the size of the header saveWAV writes.
const wavHeaderSize = 44

// Duration returns the length of a WAV file written by Stop. Any other audio
// file is an error.
func Duration(path string) (time.Duration, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()

	header := make([]byte, wavHeaderSize)
	if _, err := io.ReadFull(file, header); err != nil {
		return 0, fmt.Errorf("not a voxt recording: %w", err)
	}
	if string(header[:4]) != "RIFF" || string(header[36:40]) != "data" ||
		binary.LittleEndian.Uint32(header[28:]) != sampleRate*channels*bitsPerSample/8 {
		return 0, fmt.Errorf("not a voxt recording: %s", path)
	}
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	return durationOfSize(info.Size()), nil
}

// RecordedAt returns when a file was recorded, going by the name Stop gives:
// 2006-01-02/audio_150405.000.wav, before v0.2.0 without the milliseconds. ok is
// false for a file that voxt did not record, also for a copy of a recording
// outside the folders where voxt saves.
func RecordedAt(path, recordingsDir string) (at time.Time, ok bool) {
	recordingsDir, err := filepath.Abs(expandHome(recordingsDir)) // like NewRecorder
	if err != nil {
		return time.Time{}, false
	}
	day := filepath.Dir(path)
	if dir := filepath.Dir(day); dir != recordingsDir && dir != expandHome(FallbackDir) {
		return time.Time{}, false
	}
	if info, err := os.Lstat(day); err != nil || !info.IsDir() { // a link leads elsewhere
		return time.Time{}, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return time.Time{}, false
	}
	name := filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path)
	at, err = time.ParseInLocation("2006-01-02/audio_150405.wav", name, time.Local)
	if err != nil {
		at, err = time.ParseInLocation("2006-01-02/audio_150405.000.wav", name, time.Local)
	}
	if err != nil {
		return time.Time{}, false
	}
	if _, err := Duration(path); err != nil {
		return time.Time{}, false
	}
	return at, true
}

// durationOfSize works out the length from the file size: every recording
// has the same header and format.
func durationOfSize(size int64) time.Duration {
	const bytesPerSecond = sampleRate * channels * bitsPerSample / 8
	if size <= wavHeaderSize {
		return 0
	}
	return time.Duration(size-wavHeaderSize) * time.Second / bytesPerSecond
}

// Close cleans up resources
func (r *Recorder) Close() error {
	r.recordingMu.Lock()
	isRecording := r.recording
	r.recordingMu.Unlock()

	if isRecording {
		r.Stop()
	}

	// Terminate PortAudio (singleton - safe to call multiple times)
	paTermOnce.Do(func() {
		portaudio.Terminate()
	})
	return nil
}

// IsRecording returns whether the recorder is currently recording
func (r *Recorder) IsRecording() bool {
	r.recordingMu.Lock()
	defer r.recordingMu.Unlock()
	return r.recording
}
