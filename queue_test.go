package main

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jayhemnani9910/voxt/audio"
	"github.com/jayhemnani9910/voxt/config"
	"github.com/jayhemnani9910/voxt/db"
	"github.com/jayhemnani9910/voxt/transcribe"
	"github.com/jayhemnani9910/voxt/tray"
)

// heldGroq answers with the name of the uploaded file, once released.
type heldGroq struct {
	arrived chan string
	release chan struct{}
}

func (g *heldGroq) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	name := req.MultipartForm.File["file"][0].Filename
	g.arrived <- name
	select {
	case <-g.release:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	body := `{"text":"` + name + `","language":"english"}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// testApp is an App without a desktop, a microphone or a network. HOME is a
// temp dir with a key in the config.
func testApp(t *testing.T, groq http.RoundTripper) *App {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DISPLAY", "")
	orig := http.DefaultTransport
	http.DefaultTransport = groq
	t.Cleanup(func() { http.DefaultTransport = orig })

	cfg := config.DefaultConfig()
	cfg.GroqAPIKey = "test-key"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	database, err := db.Init()
	if err != nil {
		t.Fatal(err)
	}
	a := &App{
		config:      cfg,
		database:    database,
		transcriber: transcribe.NewTranscriber(cfg.GroqAPIKey),
		tray:        tray.NewTray(nil, nil),
		added:       make(chan struct{}, 1),
	}
	a.ctx, a.cancelFunc = context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.transcribeQueue()
		close(done)
	}()
	t.Cleanup(func() {
		a.cancelFunc()
		<-done
		database.Close()
	})
	return a
}

// writeWAV makes a silent recording of one second.
func writeWAV(t *testing.T, path string) string {
	t.Helper()
	data := make([]byte, 44+32000)
	copy(data, "RIFF")
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[28:], 32000)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecordingsAreTranscribedInOrder(t *testing.T) {
	groq := &heldGroq{arrived: make(chan string, 10), release: make(chan struct{})}
	a := testApp(t, groq)
	dir := t.TempDir()

	add := func(name string) {
		a.mu.Lock()
		a.enqueue(writeWAV(t, filepath.Join(dir, name)))
		a.mu.Unlock()
	}
	add("one.wav")
	if got := <-groq.arrived; got != "one.wav" {
		t.Fatalf("first upload is %s", got)
	}
	// More recordings end while Groq is busy with the first.
	add("two.wav")
	add("three.wav")
	select {
	case name := <-groq.arrived:
		t.Fatalf("%s was sent before the first was done", name)
	case <-time.After(50 * time.Millisecond):
	}
	close(groq.release)

	deadline := time.Now().Add(10 * time.Second)
	for {
		a.mu.Lock()
		waiting := len(a.pending)
		a.mu.Unlock()
		if waiting == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d recordings still waiting", waiting)
		}
		time.Sleep(5 * time.Millisecond)
	}

	list, err := a.database.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[2].Text != "one.wav" || list[1].Text != "two.wav" || list[0].Text != "three.wav" {
		t.Fatalf("history = %+v, want one, two, three", list)
	}
	if list[0].DurationMS != 1000 {
		t.Errorf("duration = %d ms, want 1000", list[0].DurationMS)
	}
}

func TestTranscribeCommandTakesTheLastRecording(t *testing.T) {
	groq := &heldGroq{arrived: make(chan string, 10), release: make(chan struct{})}
	close(groq.release)
	a := testApp(t, groq)

	if code := transcribeFile(""); code != 1 {
		t.Errorf("no recordings: exit code %d, want 1", code)
	}
	dir := filepath.Join(os.Getenv("HOME"), "recordings")
	writeWAV(t, filepath.Join(dir, "2026-12-29", "audio_235959.wav"))
	writeWAV(t, filepath.Join(dir, "2026-12-30", "audio_090000.wav"))
	last := writeWAV(t, filepath.Join(dir, "2026-12-30", "audio_101500.wav"))

	if got, err := audio.LastRecording(dir); err != nil || got != last {
		t.Errorf("LastRecording = %q, %v, want %q", got, err, last)
	}
	if code := transcribeFile(""); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
	list, err := a.database.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Text != "audio_101500.wav" || list[0].AudioPath != last {
		t.Errorf("history = %+v, want the last recording", list)
	}
}

func TestQuitKeepsWhatHasNoText(t *testing.T) {
	groq := &heldGroq{arrived: make(chan string, 10), release: make(chan struct{})}
	a := testApp(t, groq)
	one := writeWAV(t, filepath.Join(t.TempDir(), "one.wav"))
	two := writeWAV(t, filepath.Join(t.TempDir(), "two.wav"))
	a.mu.Lock()
	a.enqueue(one)
	a.enqueue(two)
	a.mu.Unlock()
	<-groq.arrived

	a.cancelFunc()
	time.Sleep(50 * time.Millisecond) // the queue has stopped by now
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) != 2 || a.pending[0] != one || a.pending[1] != two {
		t.Errorf("pending = %v, want both recordings", a.pending)
	}
}
