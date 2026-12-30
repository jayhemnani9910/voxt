package main

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// flakyGroq answers 500 until ok is set.
type flakyGroq struct{ ok atomic.Bool }

func (g *flakyGroq) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	status, body := http.StatusInternalServerError, "{}"
	if g.ok.Load() {
		status, body = http.StatusOK, `{"text":"`+req.MultipartForm.File["file"][0].Filename+`","language":"english"}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestTranscribeCommandFindsWhatFailed(t *testing.T) {
	groq := &flakyGroq{}
	a := testApp(t, groq)
	dir := t.TempDir()
	run := func(name string) {
		t.Helper()
		path := writeWAV(t, filepath.Join(dir, name))
		a.rememberUntranscribed(path)
		if _, ok := a.transcribe(path); !ok {
			t.Fatal("stopped early")
		}
	}
	run("one.wav")
	run("two.wav")
	groq.ok.Store(true)
	run("three.wav") // worked, so it must not come again

	if code := transcribeCommand(nil); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
	list, err := a.database.Recent(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[2].Text != "three.wav" || list[1].Text != "one.wav" || list[0].Text != "two.wav" {
		t.Errorf("history = %+v, want three, one, two", list)
	}
	if left, err := a.database.Untranscribed(); err != nil || len(left) != 0 {
		t.Errorf("still untranscribed: %v, %v", left, err)
	}
}

func TestTranscribeCommandSkipsWhatIsNotThere(t *testing.T) {
	groq := &flakyGroq{}
	groq.ok.Store(true)
	a := testApp(t, groq)
	drive := filepath.Join(t.TempDir(), "drive")
	day := filepath.Join(drive, "2026-12-30")
	if err := os.MkdirAll(day, 0700); err != nil {
		t.Fatal(err)
	}
	a.rememberUntranscribed(writeWAV(t, filepath.Join(day, "one.wav")))

	if err := os.Rename(drive, drive+"-unplugged"); err != nil {
		t.Fatal(err)
	}
	if code := transcribeCommand(nil); code != 0 {
		t.Errorf("without the drive: exit code %d, want 0", code)
	}
	if left, err := a.database.Untranscribed(); err != nil || len(left) != 1 {
		t.Errorf("forgot it without the drive: %v, %v", left, err)
	}
	if err := os.Rename(drive+"-unplugged", drive); err != nil {
		t.Fatal(err)
	}
	if code := transcribeCommand(nil); code != 0 {
		t.Errorf("with the drive back: exit code %d, want 0", code)
	}
	if list, err := a.database.Recent(10); err != nil || len(list) != 1 || list[0].Text != "one.wav" {
		t.Errorf("history = %+v, %v, want one", list, err)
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
	if left, err := a.database.Untranscribed(); err != nil || len(left) != 2 {
		t.Errorf("untranscribed = %v, %v, want both recordings", left, err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.pending) != 2 || a.pending[0] != one || a.pending[1] != two {
		t.Errorf("pending = %v, want both recordings", a.pending)
	}
}

func TestRetryHintOnlyNamesWhatWorks(t *testing.T) {
	a := testApp(t, &flakyGroq{})
	memory := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", memory)
	listed := "/home/me/recordings/one.wav"
	a.rememberUntranscribed(listed)
	inMemory := filepath.Join(memory, "voxt-recordings", "two.wav")

	if hint := a.retryHint(listed); !strings.HasSuffix(hint, "run: voxt transcribe") {
		t.Errorf("listed recording: %q", hint)
	}
	if hint := a.retryHint(inMemory); !strings.Contains(hint, "run: voxt transcribe '"+inMemory+"'") || !strings.Contains(hint, "log out") {
		t.Errorf("recording that is not listed and in memory: %q", hint)
	}
	a.database = nil
	if hint := a.retryHint(inMemory); !strings.Contains(hint, inMemory) || strings.Contains(hint, "voxt transcribe") || !strings.Contains(hint, "log out") {
		t.Errorf("in memory, without a history: %q", hint)
	}
}
