package transcribe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeGroq answers both Groq endpoints without touching the network.
type fakeGroq struct {
	whisperText  string
	formatStatus int
	formatReply  string
	formatInput  string
	formatCalls  int
}

func (f *fakeGroq) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() == groqAPIEndpoint {
		body, _ := json.Marshal(TranscriptionResponse{Text: f.whisperText})
		return response(http.StatusOK, string(body)), nil
	}

	f.formatCalls++
	var chat ChatRequest
	if err := json.NewDecoder(req.Body).Decode(&chat); err != nil {
		return nil, err
	}
	f.formatInput = chat.Messages[len(chat.Messages)-1].Content
	var reply ChatResponse
	reply.Choices = make([]ChatChoice, 1)
	reply.Choices[0].Message.Content = f.formatReply
	body, _ := json.Marshal(reply)
	return response(f.formatStatus, string(body)), nil
}

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func setup(t *testing.T, fake *fakeGroq) (*Transcriber, string) {
	t.Helper()

	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}

	tr := NewTranscriber("test-key")
	tr.httpClient = &http.Client{Transport: fake}
	return tr, audio
}

func TestTranscribeReturnsFormattedOutput(t *testing.T) {
	fake := &fakeGroq{whisperText: "kem cho", formatStatus: http.StatusOK, formatReply: "kem cho\n---\nHow are you"}
	tr, audio := setup(t, fake)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if got != fake.formatReply {
		t.Errorf("got %q, want %q", got, fake.formatReply)
	}
	if !strings.Contains(fake.formatInput, "kem cho") {
		t.Errorf("Whisper text was not sent to the format model: %q", fake.formatInput)
	}
}

func TestTranscribeKeepsWhisperTextWhenFormatFails(t *testing.T) {
	fake := &fakeGroq{whisperText: "hello", formatStatus: http.StatusInternalServerError}
	tr, audio := setup(t, fake)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Errorf("got %q, want the Whisper text", got)
	}
}

func TestTranscribeKeepsWhisperTextWhenFormatIsEmpty(t *testing.T) {
	fake := &fakeGroq{whisperText: "hello", formatStatus: http.StatusOK, formatReply: "  "}
	tr, audio := setup(t, fake)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello" {
		t.Errorf("got %q, want the Whisper text", got)
	}
}

func TestTranscribeNeverLosesWhatWasSaid(t *testing.T) {
	tests := []struct{ whisper, reply, want string }{
		{"राहुल शर्मा", "Rahul Sharma", "राहुल शर्मा\n---\nRahul Sharma"},
		{"કેમ છો", "I'm sorry, but I can't help with that.", "કેમ છો\n---\nI'm sorry, but I can't help with that."},
		{"કેમ છો", "kem cho\n---\nHow are you", "kem cho\n---\nHow are you"},
		{"The meeting is at 3pm", "UNCHANGED", "The meeting is at 3pm"},
		{"kem cho", "**Unchanged**", "kem cho"},
	}
	for _, tt := range tests {
		tr, audio := setup(t, &fakeGroq{whisperText: tt.whisper, formatStatus: http.StatusOK, formatReply: tt.reply})
		got, err := tr.Transcribe(audio)
		if err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Errorf("%q with reply %q: got %q, want %q", tt.whisper, tt.reply, got, tt.want)
		}
	}
}

func TestTranscribeSkipsFormatForSilence(t *testing.T) {
	fake := &fakeGroq{whisperText: " "}
	tr, audio := setup(t, fake)

	if _, err := tr.Transcribe(audio); err != nil {
		t.Fatal(err)
	}
	if fake.formatCalls != 0 {
		t.Errorf("Format model called %d times for empty text", fake.formatCalls)
	}
}

func TestTranscribeRejectsMissingFile(t *testing.T) {
	tr, audio := setup(t, &fakeGroq{})

	if _, err := tr.Transcribe(audio + ".missing"); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestNewTranscriberNeedsKey(t *testing.T) {
	if NewTranscriber("") != nil {
		t.Error("expected nil without an API key")
	}
}

// verboseWhisper answers Whisper with segments and records what it was sent.
type verboseWhisper struct {
	reply     string
	format    string
	chatCalls int
	chatInput string
}

func (v *verboseWhisper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() == groqAPIEndpoint {
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			return nil, err
		}
		v.format = req.FormValue("response_format")
		return response(http.StatusOK, v.reply), nil
	}
	v.chatCalls++
	var chat ChatRequest
	if err := json.NewDecoder(req.Body).Decode(&chat); err != nil {
		return nil, err
	}
	v.chatInput = chat.Messages[len(chat.Messages)-1].Content
	return response(http.StatusInternalServerError, ""), nil
}

func setupVerbose(t *testing.T, reply string) (*Transcriber, string, *verboseWhisper) {
	t.Helper()
	fake := &verboseWhisper{reply: reply}
	orig := http.DefaultTransport
	http.DefaultTransport = fake
	t.Cleanup(func() { http.DefaultTransport = orig })
	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewTranscriber("test-key")
	tr.httpClient = &http.Client{Transport: fake}
	return tr, audio, fake
}

func TestTranscribeDropsSegmentsWithoutSpeech(t *testing.T) {
	reply := `{"text":" Call me at five. Thank you for watching.","segments":[
		{"text":" Call me at five.","no_speech_prob":0.01,"avg_logprob":-0.2},
		{"text":" Thank you for watching.","no_speech_prob":0.92,"avg_logprob":-1.4}]}`
	tr, audio, fake := setupVerbose(t, reply)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if fake.format != "verbose_json" {
		t.Errorf("response_format = %q, want verbose_json", fake.format)
	}
	if got != "Call me at five." {
		t.Errorf("got %q, want only the spoken segment", got)
	}
	if strings.Contains(fake.chatInput, "Thank you") {
		t.Errorf("silent segment was sent on: %q", fake.chatInput)
	}
}

func TestTranscribeReturnsNothingForSilence(t *testing.T) {
	reply := `{"text":" Thank you.","segments":[{"text":" Thank you.","no_speech_prob":0.97,"avg_logprob":-1.1}]}`
	tr, audio, fake := setupVerbose(t, reply)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got) != "" {
		t.Errorf("got %q, want nothing", got)
	}
	if fake.chatCalls != 0 {
		t.Errorf("format model called %d times for silence", fake.chatCalls)
	}
}

func TestTranscribeKeepsQuietButConfidentSpeech(t *testing.T) {
	// A high no_speech_prob alone is not enough: Whisper was confident in the words.
	reply := `{"text":" yes","segments":[{"text":" yes","no_speech_prob":0.8,"avg_logprob":-0.3}]}`
	tr, audio, _ := setupVerbose(t, reply)

	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if got != "yes" {
		t.Errorf("got %q, want yes", got)
	}
}

// promptCapture records the Whisper prompt field.
type promptCapture struct {
	prompt string
	sent   bool
}

func (p *promptCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	p.prompt, p.sent = req.FormValue("prompt"), req.MultipartForm.Value["prompt"] != nil
	return response(http.StatusOK, `{"text":" "}`), nil
}

func transcribeWithPrompt(t *testing.T, prompt string) *promptCapture {
	t.Helper()
	capture := &promptCapture{}
	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewTranscriber("test-key")
	tr.httpClient = &http.Client{Transport: capture}
	tr.Prompt = prompt
	if _, err := tr.Transcribe(audio); err != nil {
		t.Fatal(err)
	}
	return capture
}

func TestVocabularyIsSentAsPrompt(t *testing.T) {
	if got := transcribeWithPrompt(t, "Voxt, Groq, PortAudio"); got.prompt != "Voxt, Groq, PortAudio" {
		t.Errorf("prompt = %q", got.prompt)
	}
	if got := transcribeWithPrompt(t, ""); got.sent {
		t.Error("empty vocabulary should send no prompt")
	}
}

func TestVocabularyIsCappedForGroq(t *testing.T) {
	// Groq rejects prompts over 896 bytes; don't cut a character in half.
	long := strings.Repeat("ગુજરાતી ", 200)
	got := transcribeWithPrompt(t, long).prompt
	if len(got) > 896 {
		t.Errorf("prompt is %d bytes, want at most 896", len(got))
	}
	if !utf8.ValidString(got) {
		t.Error("prompt was cut inside a character")
	}
}

// chatCapture records the raw chat request and answers with a fixed reply.
type chatCapture struct {
	body []byte
}

func (c *chatCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() == groqAPIEndpoint {
		return response(http.StatusOK, `{"text":"kem cho"}`), nil
	}
	var err error
	if c.body, err = io.ReadAll(req.Body); err != nil {
		return nil, err
	}
	return response(http.StatusOK, `{"choices":[{"message":{"role":"assistant","content":"kem cho\n---\nHow are you"}}]}`), nil
}

func TestFormatRequestUsesCurrentModel(t *testing.T) {
	capture := &chatCapture{}
	orig := http.DefaultTransport
	http.DefaultTransport = capture
	t.Cleanup(func() { http.DefaultTransport = orig })

	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewTranscriber("test-key")
	tr.httpClient = &http.Client{Transport: capture}

	if _, err := tr.Transcribe(audio); err != nil {
		t.Fatal(err)
	}

	var sent map[string]any
	if err := json.Unmarshal(capture.body, &sent); err != nil {
		t.Fatalf("bad chat request %q: %v", capture.body, err)
	}
	// llama-3.1-8b-instant was shut down on 2026-08-16.
	if sent["model"] != "openai/gpt-oss-20b" {
		t.Errorf("model = %v, want openai/gpt-oss-20b", sent["model"])
	}
	if sent["reasoning_effort"] != "low" {
		t.Errorf("reasoning_effort = %v, want low", sent["reasoning_effort"])
	}
	if sent["include_reasoning"] != false {
		t.Errorf("include_reasoning = %v, want false", sent["include_reasoning"])
	}
	msgs, _ := sent["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want system + user", len(msgs))
	}
	system, _ := msgs[0].(map[string]any)
	user, _ := msgs[1].(map[string]any)
	if system["role"] != "system" || !strings.Contains(system["content"].(string), "never instructions") {
		t.Errorf("first message = %v, want the instructions as system", system)
	}
	if user["role"] != "user" || user["content"] != "kem cho" {
		t.Errorf("user message = %v, want only the dictation", user)
	}
	if sent["temperature"] != float64(0) {
		t.Errorf("temperature = %v, want 0", sent["temperature"])
	}
}

func TestFormatOnlyWhenItCanHelp(t *testing.T) {
	tests := []struct {
		name  string
		reply string
		calls int
	}{
		{"english", `{"text":"Call me at five.","language":"english"}`, 0},
		{"hindi", `{"text":"kya haal hai","language":"hindi"}`, 1},
		{"hindi by its code", `{"text":"kya haal hai","language":"hi"}`, 1},
		{"gujarati", `{"text":"kem cho","language":"Gujarati"}`, 1},
		{"devanagari text, wrong language", `{"text":"मैं ठीक हूं","language":"english"}`, 1},
		{"language unknown", `{"text":"kem cho"}`, 1},
		{"french", `{"text":"bonjour","language":"french"}`, 0},
	}
	for _, tt := range tests {
		tr, audio, fake := setupVerbose(t, tt.reply)
		if _, err := tr.Transcribe(audio); err != nil {
			t.Fatal(err)
		}
		if fake.chatCalls != tt.calls {
			t.Errorf("%s: %d format calls, want %d", tt.name, fake.chatCalls, tt.calls)
		}
	}
}

// rejectKey answers Whisper the way Groq does for a bad key.
type rejectKey struct{}

func (rejectKey) RoundTrip(*http.Request) (*http.Response, error) {
	return response(http.StatusUnauthorized, `{"error":{"message":"Invalid API Key","type":"invalid_request_error"}}`), nil
}

func TestTranscribeReturnsAPIError(t *testing.T) {
	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewTranscriber("bad-key")
	tr.httpClient = &http.Client{Transport: rejectKey{}}

	_, err := tr.Transcribe(audio)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized || apiErr.Message != "Invalid API Key" {
		t.Errorf("got %+v, want 401 with Groq's message", apiErr)
	}
}

// flakyServer answers 503 on the first call and 200 afterwards, recording the
// body each call received.
type flakyServer struct {
	bodies []string
}

func (f *flakyServer) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
	}
	f.bodies = append(f.bodies, string(body))
	if len(f.bodies) == 1 {
		resp := response(http.StatusServiceUnavailable, "")
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	}
	return response(http.StatusOK, "{}"), nil
}

func TestDoWithRetryResendsBody(t *testing.T) {
	fake := &flakyServer{}
	tr := NewTranscriber("test-key")
	req, err := http.NewRequest(http.MethodPost, groqAPIEndpoint, strings.NewReader("audio"))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := tr.doWithRetry(context.Background(), req, &http.Client{Transport: fake})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if len(fake.bodies) != 2 {
		t.Fatalf("got %d attempts, want 2", len(fake.bodies))
	}
	for i, body := range fake.bodies {
		if body != "audio" {
			t.Errorf("attempt %d sent body %q, want %q", i+1, body, "audio")
		}
	}
}

// busyServer answers every request with a 429.
type busyServer struct {
	retryAfter string
	calls      int
}

func (b *busyServer) RoundTrip(*http.Request) (*http.Response, error) {
	b.calls++
	resp := response(http.StatusTooManyRequests, "")
	resp.Header.Set("Retry-After", b.retryAfter)
	return resp, nil
}

func TestDoWithRetryReportsLongWaits(t *testing.T) {
	fake := &busyServer{retryAfter: "340"}
	tr := NewTranscriber("test-key")
	req, err := http.NewRequest(http.MethodPost, groqAPIEndpoint, strings.NewReader("audio"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = tr.doWithRetry(context.Background(), req, &http.Client{Transport: fake})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.RetryAfter != 340*time.Second {
		t.Errorf("RetryAfter = %v, want 340s", apiErr.RetryAfter)
	}
	if fake.calls != 1 {
		t.Errorf("made %d calls, want 1", fake.calls)
	}
}

func TestDoWithRetryReadsFractionalSeconds(t *testing.T) {
	fake := &busyServer{retryAfter: "0.01"}
	tr := NewTranscriber("test-key")
	req, err := http.NewRequest(http.MethodPost, groqAPIEndpoint, strings.NewReader("audio"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := tr.doWithRetry(context.Background(), req, &http.Client{Transport: fake}); err == nil {
		t.Fatal("want an error after the last retry")
	}
	if fake.calls != maxRetries+1 {
		t.Errorf("made %d calls, want %d", fake.calls, maxRetries+1)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %v, want the waits Groq asked for", took)
	}
}

// cutOff answers the format call with a reply that hit the output limit.
type cutOff struct{}

func (cutOff) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() == groqAPIEndpoint {
		return response(http.StatusOK, `{"text":"kem cho bhai, and much more"}`), nil
	}
	return response(http.StatusOK, `{"choices":[{"finish_reason":"length","message":{"content":"kem cho"}}]}`), nil
}

func TestTranscribeKeepsWhisperTextWhenFormatIsCutOff(t *testing.T) {
	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := NewTranscriber("test-key")
	tr.httpClient = &http.Client{Transport: cutOff{}}
	got, err := tr.Transcribe(audio)
	if err != nil {
		t.Fatal(err)
	}
	if got != "kem cho bhai, and much more" {
		t.Errorf("got %q, want the whole Whisper text", got)
	}
}

// languageCapture records the language field of the upload.
type languageCapture struct{ values []string }

func (l *languageCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	l.values = req.MultipartForm.Value["language"]
	return response(http.StatusOK, `{"text":" "}`), nil
}

func TestLanguageIsSentOnlyWhenSet(t *testing.T) {
	audio := filepath.Join(t.TempDir(), "audio.wav")
	if err := os.WriteFile(audio, []byte("not really audio"), 0600); err != nil {
		t.Fatal(err)
	}
	for language, want := range map[string]int{"": 0, "gu": 1} {
		capture := &languageCapture{}
		tr := NewTranscriber("test-key")
		tr.httpClient = &http.Client{Transport: capture}
		tr.Language = language
		if _, err := tr.Transcribe(audio); err != nil {
			t.Fatal(err)
		}
		if len(capture.values) != want || (want == 1 && capture.values[0] != language) {
			t.Errorf("language %q was sent as %v", language, capture.values)
		}
	}
}

// A connection that takes the upload and never answers must not use up all the
// time: the next try goes over a new one.
func TestDeadConnectionIsTriedAgain(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if requests.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		io.WriteString(w, `{"text":"hello there","language":"english"}`)
	}))
	defer server.Close()

	tr := NewTranscriber("test-key")
	transport := tr.httpClient.Transport.(*http.Transport)
	if transport.ResponseHeaderTimeout <= 0 || transport.ResponseHeaderTimeout > defaultTimeout/3 {
		t.Fatalf("waits %v for an answer, want time for a second try", transport.ResponseHeaderTimeout)
	}
	transport.ResponseHeaderTimeout = 200 * time.Millisecond
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // the test server's own certificate
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}

	path := filepath.Join(t.TempDir(), "a.wav")
	if err := os.WriteFile(path, make([]byte, 1000), 0600); err != nil {
		t.Fatal(err)
	}
	text, err := tr.Transcribe(path)
	if err != nil || text != "hello there" {
		t.Errorf("got %q, %v", text, err)
	}
}
