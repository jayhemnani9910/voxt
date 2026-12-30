package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jayhemnani9910/voxt/audio"
	"github.com/jayhemnani9910/voxt/clipboard"
	"github.com/jayhemnani9910/voxt/config"
	"github.com/jayhemnani9910/voxt/db"
	"github.com/jayhemnani9910/voxt/hotkey"
	"github.com/jayhemnani9910/voxt/notify"
	"github.com/jayhemnani9910/voxt/transcribe"
	"github.com/jayhemnani9910/voxt/tray"
)

//go:embed assets/beep_start.wav assets/beep_stop.wav
var soundFS embed.FS

//go:embed assets/icon_idle.png assets/icon_recording.png
var iconFS embed.FS

// AppState represents the current state of the application
type AppState int

const (
	StateIdle AppState = iota
	StateRecording
	StateTranscribing
)

type App struct {
	// UI components
	tray     *tray.Tray
	notifier *notify.Notifier

	// Core components
	config         *config.Config
	recorder       *audio.Recorder
	transcriber    *transcribe.Transcriber
	database       *db.DB
	hotkeyListener *hotkey.HotkeyListener

	// State
	state      AppState
	mu         sync.Mutex
	ctx        context.Context
	cancelFunc context.CancelFunc
}

const usage = `Usage:
  voxt                 run the tray app
  voxt history [N]     print the last N transcriptions (default 20)
  voxt version         print the version
`

// Version is set by the Makefile from git describe. go install builds get
// the module version from the build info instead.
var Version = "dev"

func version() string {
	if Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return Version
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	if len(os.Args) > 1 {
		os.Exit(runCommand(os.Args[1:]))
	}

	// Two copies would fight over the mic, the hotkey and the clipboard,
	// and a USR1 shortcut would toggle both.
	if err := lockSingleInstance(); err != nil {
		fmt.Fprintf(os.Stderr, "voxt: %v\n", err)
		os.Exit(1)
	}

	app := &App{
		state: StateIdle,
	}

	// Caught before init: a shortcut pressed while voxt is still starting
	// would otherwise kill it (SIGUSR1's default action).
	toggleCh := make(chan os.Signal, 1)
	signal.Notify(toggleCh, syscall.SIGUSR1)

	if err := app.init(); err != nil {
		log.Fatalf("Failed to initialize: %v", err)
	}

	// Ctrl+C or a logout (SIGTERM) used to kill the process outright,
	// skipping cleanup and losing a recording in progress. Quit the tray
	// instead, so Run returns and cleanup runs.
	// SIGUSR1 toggles recording, so a desktop shortcut running
	// `pkill -USR1 -x voxt` works without the input group.
	// Separate channels, so a quit is not dropped while a toggle is busy
	// playing a beep or stopping the stream.
	quitCh := make(chan os.Signal, 1)
	signal.Notify(quitCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-quitCh
		// A second Ctrl+C kills voxt, in case cleanup hangs.
		signal.Stop(quitCh)
		log.Printf("Received %v, quitting", sig)
		app.tray.Quit()
	}()
	go func() {
		for range toggleCh {
			app.toggleRecording()
		}
	}()

	// Run the tray (blocking)
	app.tray.Run(func() {
		if strings.EqualFold(app.config.Hotkey, "none") {
			log.Println("voxt started")
		} else {
			log.Println("voxt started - press", app.config.Hotkey, "to toggle recording")
		}
	})

	app.cleanup()
}

func (a *App) init() error {
	// Initialize context
	a.ctx, a.cancelFunc = context.WithCancel(context.Background())

	// Load config
	cfg, err := config.Load()
	if err != nil {
		log.Printf("Config load warning: %v", err)
		cfg = config.DefaultConfig()
	}
	a.config = cfg

	// Initialize database
	database, err := db.Init()
	if err != nil {
		log.Printf("Database init warning: %v", err)
	}
	a.database = database

	// Initialize clipboard
	if err := clipboard.Init(); err != nil {
		log.Printf("Clipboard init warning: %v", err)
	}

	// Initialize notifier (DBus)
	notifier, err := notify.NewNotifier()
	if err != nil {
		log.Printf("Notifier init warning: %v", err)
	} else {
		a.notifier = notifier
	}

	// Say it now, not after the user has dictated something.
	if cfg.GroqAPIKey == "" {
		log.Println("No API key configured - set it in settings")
		a.showError("No Groq API key yet. Add it in Settings (" + configPathForUser() + ").")
	}

	// Initialize transcriber
	a.transcriber = transcribe.NewTranscriber(cfg.GroqAPIKey)

	// Initialize recorder
	recorder, err := audio.NewRecorder(cfg.RecordingsDir)
	if err != nil {
		return err
	}
	a.recorder = recorder

	// Start goroutine to monitor recorder errors
	go a.monitorRecorderErrors()

	// Load tray icons
	idleIcon, err := iconFS.ReadFile("assets/icon_idle.png")
	if err != nil {
		return err
	}
	recordingIcon, err := iconFS.ReadFile("assets/icon_recording.png")
	if err != nil {
		return err
	}

	// Create tray
	a.tray = tray.NewTray(idleIcon, recordingIcon)
	a.tray.SetOnSettings(a.showSettings)

	if ok, err := tray.HostAvailable(); err == nil && !ok {
		log.Println("No tray host on the session bus; the tray icon won't show")
		a.showError("No system tray found, so the voxt icon won't show. On GNOME, install the AppIndicator extension. Quit with: pkill -x voxt")
	}

	// Initialize hotkey listener. "none" turns it off for people who toggle
	// with a desktop shortcut instead and don't want the input group.
	if strings.EqualFold(cfg.Hotkey, "none") {
		log.Println("Built-in hotkey off; toggle with pkill -USR1 -x voxt")
		return nil
	}
	hk, err := hotkey.NewHotkeyListener(cfg.Hotkey, func() {
		a.toggleRecording()
	})
	if err != nil {
		log.Printf("Hotkey init warning: %v", err)
		a.showError("Hotkey not working: " + err.Error())
	} else {
		a.hotkeyListener = hk
		go func() {
			if err := hk.Start(); err != nil {
				// Most often the user is not in the input group yet. Only
				// logging it left a tray icon that never reacted to the key.
				log.Printf("Hotkey listener error: %v", err)
				a.showError("Hotkey not working: " + err.Error())
			}
		}()
	}

	return nil
}

// showError shows an error notification if notifications work.
func (a *App) showError(message string) {
	if a.notifier != nil {
		a.notifier.ShowError(message)
	}
}

func (a *App) monitorRecorderErrors() {
	if a.recorder == nil {
		return
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case err := <-a.recorder.ErrChan:
			if err != nil {
				log.Printf("Recorder error: %v", err)
				if a.notifier != nil {
					a.notifier.ShowError("Recording error: " + err.Error())
				}
				// The recorder goroutine has exited but the recorder still counts
				// as recording; Stop clears that (or every later Start fails) and
				// saves what was captured, e.g. at the 10 minute cap.
				a.mu.Lock()
				if a.state == StateRecording {
					if audioPath, err := a.recorder.Stop(); err == nil {
						a.state = StateTranscribing
						a.tray.SetTranscribing()
						go a.transcribeAndNotify(audioPath)
					} else {
						a.tray.SetIdle()
						log.Printf("Recording stop after error failed: %v", err)
						a.state = StateIdle
					}
				}
				a.mu.Unlock()
			}
		}
	}
}

func (a *App) toggleRecording() {
	a.mu.Lock()
	defer a.mu.Unlock()

	switch a.state {
	case StateIdle:
		a.startRecording()
	case StateRecording:
		a.stopRecording()
	case StateTranscribing:
		// Ignore - already processing
	}
}

func (a *App) startRecording() {
	if a.recorder == nil {
		log.Println("Recorder not available")
		if a.notifier != nil {
			a.notifier.ShowError("Microphone not available")
		}
		return
	}

	log.Println("Starting recording...")

	// Update tray icon
	a.tray.SetRecording()

	// Play start beep
	a.playBeep("start")

	// Set state before starting recording
	a.state = StateRecording

	// Start recording
	if err := a.recorder.Start(); err != nil {
		log.Printf("Recording start failed: %v", err)
		a.state = StateIdle
		a.tray.SetIdle()
		if a.notifier != nil {
			a.notifier.ShowError("Failed to start recording")
		}
		return
	}
}

func (a *App) stopRecording() {
	if a.recorder == nil {
		return
	}

	log.Println("Stopping recording...")

	// Stop recording before the beep, so the beep is not in the audio
	audioPath, err := a.recorder.Stop()
	a.playBeep("stop")
	if err != nil {
		log.Printf("Recording stop failed: %v", err)
		a.tray.SetIdle()
		a.state = StateIdle
		if a.notifier != nil {
			a.notifier.ShowError("Failed to save recording")
		}
		return
	}

	log.Printf("Audio saved: %s", audioPath)

	a.state = StateTranscribing
	a.tray.SetTranscribing()

	// Transcribe in background
	go a.transcribeAndNotify(audioPath)
}

func (a *App) transcribeAndNotify(audioPath string) {
	defer func() {
		a.mu.Lock()
		a.state = StateIdle
		a.tray.SetIdle()
		a.mu.Unlock()
	}()

	// Check context before starting
	if a.ctx.Err() != nil {
		log.Println("Transcription cancelled: context done")
		return
	}

	// The key may have been added or corrected in Settings since startup;
	// pick it up. Only checking for an empty key kept a mistyped one until
	// restart. The vocabulary is reread the same way.
	if cfg, err := config.Load(); err == nil {
		if cfg.GroqAPIKey != "" && cfg.GroqAPIKey != a.config.GroqAPIKey {
			a.config.GroqAPIKey = cfg.GroqAPIKey
			a.transcriber = transcribe.NewTranscriber(cfg.GroqAPIKey)
		}
		a.config.Vocabulary = cfg.Vocabulary
	}
	if a.transcriber != nil {
		a.transcriber.Prompt = a.config.Vocabulary
	}

	if a.config.GroqAPIKey == "" {
		log.Println("No API key configured")
		if a.notifier != nil {
			a.notifier.ShowError("No API key configured. Set it in Settings.")
		}
		return
	}

	if a.transcriber == nil {
		log.Println("Transcriber not initialized - API key may be empty")
		if a.notifier != nil {
			a.notifier.ShowError("API key not configured")
		}
		return
	}

	// Transcribe with context for cancellation support
	text, err := a.transcriber.TranscribeWithContext(a.ctx, audioPath)
	// Quitting cancels the request; that is not a failure to show.
	if a.ctx.Err() != nil {
		log.Println("Transcription cancelled: context done")
		return
	}
	if err != nil {
		log.Printf("Transcription failed: %v", err)
		a.showError(failureMessage(err))
		return
	}

	// Nothing said (or only noise Whisper made words from): keep the
	// clipboard as it was.
	if strings.TrimSpace(text) == "" {
		log.Println("No speech detected")
		a.showError("No speech detected")
		return
	}

	// Save to database
	saved := false
	if a.database != nil {
		length, err := audio.Duration(audioPath)
		if err != nil {
			log.Printf("Failed to read the recording's length: %v", err)
		}
		if _, err := a.database.Save(text, audioPath, length.Milliseconds()); err != nil {
			log.Printf("Failed to save to database: %v", err)
		} else {
			saved = true
		}
	}

	// Copy to clipboard immediately
	if err := clipboard.Copy(text); err != nil {
		// Saying "Transcription Complete" here made people paste whatever
		// was on the clipboard before.
		log.Printf("Clipboard copy failed: %v", err)
		message := "Couldn't copy to the clipboard: " + err.Error() + "."
		if saved {
			message += " The text is in voxt history."
		}
		a.showError(message)
		return
	}
	log.Println("Text copied to clipboard")

	// Show notification
	if a.notifier != nil {
		if err := a.notifier.ShowTranscription(text); err != nil {
			log.Printf("Failed to show notification: %v", err)
		}
	}
}

func (a *App) playBeep(beepType string) {
	var filename string
	if beepType == "start" {
		filename = "assets/beep_start.wav"
	} else {
		filename = "assets/beep_stop.wav"
	}

	data, err := soundFS.ReadFile(filename)
	if err != nil {
		log.Printf("Could not load beep sound: %v", err)
		return
	}

	// Write to temp file and play with paplay
	tmpFile, err := os.CreateTemp("", "voxt_beep_*.wav")
	if err != nil {
		return
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		return
	}

	// Close file before playing
	tmpFile.Close()

	// Try paplay first (PulseAudio/PipeWire), then aplay (ALSA)
	// Use timeout context to prevent zombie processes
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := exec.CommandContext(ctx, "paplay", tmpPath).Run(); err != nil {
		// Try aplay as fallback
		ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel2()
		exec.CommandContext(ctx2, "aplay", "-q", tmpPath).Run()
	}
}

func (a *App) showSettings() {
	// For now, open config file with xdg-open
	// TODO: Implement GTK4 settings panel in a separate process
	configPath, err := config.GetConfigPath()
	if err != nil {
		log.Printf("Failed to get config path: %v", err)
		return
	}
	log.Printf("Opening settings: %s", configPath)
	cmd := exec.Command("xdg-open", configPath)
	if err := cmd.Start(); err != nil {
		log.Printf("Failed to open settings: %v", err)
		return
	}
	go cmd.Wait() // reap the child
}

func (a *App) cleanup() {
	log.Println("Cleaning up...")

	// Cancel context first
	if a.cancelFunc != nil {
		a.cancelFunc()
	}

	if a.hotkeyListener != nil {
		a.hotkeyListener.Stop()
	}
	if a.recorder != nil {
		// Save a recording that was still going, and say where it is: there
		// is no time left to transcribe it.
		a.mu.Lock()
		if a.recorder.IsRecording() {
			if path, err := a.recorder.Stop(); err == nil {
				log.Printf("Recording saved but not transcribed: %s", path)
			}
		}
		a.mu.Unlock()
		a.recorder.Close()
	}
	if a.database != nil {
		a.database.Close()
	}
	if a.notifier != nil {
		a.notifier.Close()
	}
}

// runCommand runs a command-line subcommand and returns the exit code.
func runCommand(args []string) int {
	switch args[0] {
	case "history":
		limit := 20
		if len(args) > 1 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "voxt history: %q is not a positive number\n", args[1])
				return 2
			}
			limit = n
		}
		return printHistory(limit)
	case "version", "--version":
		fmt.Println("voxt", version())
		return 0
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "voxt: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

// printHistory prints recent transcriptions, oldest first so the newest
// ends up next to the prompt.
func printHistory(limit int) int {
	database, err := db.Init()
	if err != nil {
		fmt.Fprintf(os.Stderr, "voxt history: %v\n", err)
		return 1
	}
	defer database.Close()

	list, err := database.Recent(limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "voxt history: %v\n", err)
		return 1
	}
	if len(list) == 0 {
		fmt.Println("No transcriptions yet.")
		return 0
	}
	for i := len(list) - 1; i >= 0; i-- {
		t := list[i]
		text := strings.ReplaceAll(t.Text, "\n", "\n                  ")
		fmt.Printf("%s  %s\n", t.Timestamp.Local().Format("2006-01-02 15:04"), text)
	}
	return 0
}

// instanceLock stays open while voxt runs; the kernel drops the lock when
// the process exits, even after a crash.
var instanceLock *os.File

// lockSingleInstance fails if another voxt already holds the lock.
func lockSingleInstance() error {
	// Without XDG_RUNTIME_DIR the lock is in the shared /tmp, so it is
	// named per user; one fixed name would let one user block the rest.
	path := filepath.Join(os.TempDir(), fmt.Sprintf("voxt-%d.lock", os.Getuid()))
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		path = filepath.Join(dir, "voxt.lock")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("cannot open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return fmt.Errorf("already running")
		}
		return fmt.Errorf("cannot lock %s: %w", f.Name(), err)
	}
	instanceLock = f
	return nil
}

// configPathForUser returns the config path for messages, or a generic hint.
func configPathForUser() string {
	if path, err := config.GetConfigPath(); err == nil {
		return path
	}
	return "~/.config/voxt/config.json"
}

// failureMessage turns a transcription error into a notification that says
// what to do; "Transcription failed" alone left people guessing.
func failureMessage(err error) string {
	var apiErr *transcribe.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized:
		return "Groq rejected the API key. Check it in Settings."
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests:
		return "Groq rate limit reached. Try again in " + waitTime(apiErr.RetryAfter) + "."
	case errors.As(err, &apiErr) && apiErr.StatusCode >= 500:
		return fmt.Sprintf("Groq returned an error (%d). Try again.", apiErr.StatusCode)
	case errors.As(err, &apiErr):
		// A 400 or 413 fails the same way on retry; Groq's message says why.
		return fmt.Sprintf("Groq returned an error (%d): %s", apiErr.StatusCode, apiErr.Message)
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return "Groq didn't answer in time. Try again."
	}
	// Only dial and DNS errors mean offline; every client error is a
	// net.Error, TLS and proxy ones included.
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return "Can't reach Groq. Check your internet connection."
	}
	return "Transcription failed: " + err.Error()
}

// waitTime says how long to wait in whole minutes, at least one.
func waitTime(d time.Duration) string {
	minutes := int((d + time.Minute - 1) / time.Minute)
	if minutes <= 1 {
		return "a minute"
	}
	return fmt.Sprintf("%d minutes", minutes)
}
