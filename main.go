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
	"slices"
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
	"github.com/jayhemnani9910/voxt/paste"
	"github.com/jayhemnani9910/voxt/transcribe"
	"github.com/jayhemnani9910/voxt/tray"
)

//go:embed assets/beep_start.wav assets/beep_stop.wav
var soundFS embed.FS

//go:embed assets/icon_idle.png assets/icon_recording.png
var iconFS embed.FS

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
	paster         *paste.Paster

	// State. Recordings are transcribed one at a time, in order, so a new one
	// can start while the last is still at Groq. pending holds the paths of
	// those without a text yet, the one at Groq first.
	recording  bool
	pending    []string
	added      chan struct{} // wakes transcribeQueue
	mu         sync.Mutex
	ctx        context.Context
	cancelFunc context.CancelFunc

	// The last mistake in the config file the user was told about. Only
	// transcribeQueue uses it.
	configProblem string
}

const usage = `Usage:
  voxt                 run the tray app
  voxt history [N]     print the last N transcriptions (default 20)
  voxt transcribe [F]  transcribe audio files (default: recordings without a text)
  voxt autostart on    start voxt when you log in ("off" to stop that)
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
		// A dictation shortcut (pkill -USR1 -x voxt) is not for this process.
		signal.Ignore(syscall.SIGUSR1)
		os.Exit(runCommand(os.Args[1:]))
	}

	// Without this, the next line in the log kills voxt when whatever reads
	// the log is gone, for example after Ctrl+C on "voxt 2>&1 | tee log".
	signal.Ignore(syscall.SIGPIPE)

	// Two copies would fight over the mic, the hotkey and the clipboard,
	// and a USR1 shortcut would toggle both.
	if err := lockSingleInstance(); err != nil {
		fmt.Fprintf(os.Stderr, "voxt: %v\n", err)
		os.Exit(1)
	}

	app := &App{}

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
	// Closing the terminal voxt runs in, unless it was started with nohup.
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(quitCh, syscall.SIGHUP)
	}
	go func() {
		sig := <-quitCh
		// A second Ctrl+C kills voxt, in case cleanup hangs. Not a second
		// SIGHUP: closing a terminal sends two.
		signal.Reset(syscall.SIGINT, syscall.SIGTERM)
		log.Printf("Received %v, quitting", sig)
		app.tray.Quit()
	}()
	go func() {
		// Holding the shortcut down repeats it, first after 500 ms on GNOME
		// and 600 ms on KDE and sway.
		var last time.Time
		for range toggleCh {
			if time.Since(last) >= 700*time.Millisecond {
				app.toggleRecording()
			}
			// After the toggle: opening a slow mic takes a while, and the
			// repeats from then are waiting.
			last = time.Now()
		}
	}()

	go app.quitWithDesktop()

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
	a.added = make(chan struct{}, 1)

	// Load config
	cfg, err := config.Load()
	if err != nil {
		log.Printf("Config load warning: %v", err)
		cfg = config.DefaultConfig()
	}
	configErr := err
	a.config = cfg

	// Initialize database
	database, dbErr := db.Init()
	if dbErr != nil {
		log.Printf("Database init warning: %v", dbErr)
	}
	a.database = database

	// Initialize notifier (DBus)
	notifier, err := notify.NewNotifier()
	if err != nil {
		log.Printf("Notifier init warning: %v", err)
	} else {
		a.notifier = notifier
	}

	// Say it now, not after the user has dictated something.
	if configErr != nil {
		a.showError("Can't read " + configPathForUser() + ", " + configErr.Error() + ". Correct it and restart voxt. Until then the hotkey is F9 and recordings go to ~/recordings.")
	} else if cfg.GroqAPIKey == "" {
		log.Println("No API key configured - set it in settings")
		a.showError("No Groq API key yet. Add it in Settings (" + configPathForUser() + ").")
	}

	if dbErr != nil {
		a.showError("Can't open ~/.local/share/voxt/history.db, so voxt history won't get your dictations: " + dbErr.Error())
	}

	// Initialize transcriber
	a.transcriber = transcribe.NewTranscriber(cfg.GroqAPIKey)

	// Initialize recorder
	recorder, err := audio.NewRecorder(cfg.RecordingsDir)
	if err != nil {
		return err
	}
	a.recorder = recorder
	if err := recorder.CheckDir(); err != nil {
		log.Printf("Recordings folder not usable: %v", err)
		a.showError("Can't save recordings in " + cfg.RecordingsDir + ", so they go to " + audio.FallbackDir + ": " + err.Error())
	}

	path, err := recorder.RecoverUnfinished()
	if err != nil {
		log.Printf("Recovering a recording from before a crash: %v", err)
		a.showError("Can't recover a recording from before a crash: " + err.Error())
	}
	if path != "" {
		log.Printf("Recovered a recording from before a crash: %s", path)
		a.rememberUntranscribed(path)
	}
	a.tellUntranscribed()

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
	a.tray.SetOnToggle(a.toggleRecording)
	go a.transcribeQueue()
	go a.deleteOldRecordingsHourly()

	go a.checkTray()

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

// showError shows an error notification if notifications work. It does not
// wait for it: while the desktop is still starting, that can take a while.
func (a *App) showError(message string) <-chan struct{} {
	done := make(chan struct{})
	if a.notifier == nil {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		if err := a.notifier.ShowError(message); err != nil {
			log.Printf("Failed to show notification: %v", err)
		}
	}()
	return done
}

// trayWait gives the desktop time to start its tray after a login.
const trayWait = 10 * time.Second

// checkTray warns when nothing shows tray icons, as on stock GNOME. The
// notification comes once, not on every start; the log says it each time.
func (a *App) checkTray() {
	select {
	case <-a.ctx.Done():
		return
	case <-time.After(trayWait):
	}
	if ok, err := tray.HostAvailable(); err != nil || ok {
		return
	}
	log.Println("No system tray found; the tray icon won't show")

	dataDir, err := db.DataDir()
	if err != nil {
		return
	}
	marker := filepath.Join(dataDir, "no-tray-notice-shown")
	if _, err := os.Stat(marker); err == nil {
		return
	}
	a.showError("No system tray found, so the voxt icon won't show. On GNOME, install the AppIndicator extension. Quit with: pkill -x voxt")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		log.Printf("Could not remember the tray notice: %v", err)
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
				message := "The microphone went away, so the recording stopped. The text up to there is on the way."
				if errors.Is(err, audio.ErrMaxDuration) {
					message = "Stopped after 10 minutes, the longest a recording can be. Its text is on the way."
				}
				// The recorder goroutine has exited but the recorder still counts
				// as recording; Stop clears that (or every later Start fails) and
				// saves what was captured, e.g. at the 10 minute cap.
				a.mu.Lock()
				if a.recording {
					a.recording = false
					if audioPath, err := a.recorder.Stop(); err == nil {
						a.enqueue(audioPath)
						go a.playBeep("stop")
					} else {
						log.Printf("Recording stop after error failed: %v", err)
						message = "The recording stopped and couldn't be saved: " + err.Error()
					}
					a.updateTray()
				}
				a.mu.Unlock()
				a.showError(message)
			}
		}
	}
}

func (a *App) toggleRecording() {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.ctx.Err() != nil {
		return // quitting
	}
	if a.recording {
		a.stopRecording()
	} else {
		a.startRecording()
	}
}

// updateTray shows what voxt is doing. Call it with mu held.
func (a *App) updateTray() {
	switch {
	case a.recording:
		a.tray.SetRecording()
	case len(a.pending) > 0:
		a.tray.SetTranscribing()
	default:
		a.tray.SetIdle()
	}
}

// enqueue hands a saved recording to transcribeQueue. Call it with mu held.
func (a *App) enqueue(audioPath string) {
	a.pending = append(a.pending, audioPath)
	a.rememberUntranscribed(audioPath)
	select {
	case a.added <- struct{}{}:
	default:
	}
}

// rememberUntranscribed notes a recording for voxt transcribe, until it has a
// text. It is written before the upload, so a crash doesn't lose it.
func (a *App) rememberUntranscribed(audioPath string) {
	if a.database != nil {
		if err := a.database.AddUntranscribed(audioPath); err != nil {
			log.Printf("Failed to remember %s: %v", audioPath, err)
		}
	}
	if a.recorder != nil {
		a.recorder.DropCopy()
	}
}

// tellUntranscribed says at start that recordings have no text: after a crash
// or a logout nobody was there to say it.
func (a *App) tellUntranscribed() {
	if a.database == nil {
		return
	}
	paths, err := a.database.Untranscribed()
	if err != nil {
		log.Printf("Unknown which recordings have no text: %v", err)
		return
	}
	count, inMemory := 0, false
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			count++
			inMemory = inMemory || audio.InMemory(path)
		}
	}
	if count == 0 {
		return
	}
	message := "1 recording has no text yet."
	if count > 1 {
		message = fmt.Sprintf("%d recordings have no text yet.", count)
	}
	message += " To get it, run: voxt transcribe"
	if inMemory {
		message += " (before you log out: not everything could be saved on disk)"
	}
	a.showError(message)
}

// desktopSocket returns the socket of the desktop voxt was started in, or "".
func desktopSocket() string {
	if socket := os.Getenv("WAYLAND_DISPLAY"); socket != "" {
		if filepath.IsAbs(socket) {
			return socket
		}
		return filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), socket)
	}
	// ":0" or ":0.0"; with a host in front, as in ssh -X, it is no socket.
	if display, ok := strings.CutPrefix(os.Getenv("DISPLAY"), ":"); ok {
		number, _, _ := strings.Cut(display, ".")
		return "/tmp/.X11-unix/X" + number
	}
	return ""
}

// quitWithDesktop quits voxt when the desktop it was started in ends. Sway and
// X11 window managers leave the programs they started running, and voxt went on
// recording after the logout.
func (a *App) quitWithDesktop() {
	socket := desktopSocket()
	if socket == "" {
		return
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		log.Printf("Can't tell when the desktop ends: %v", err)
		return
	}
	for {
		conn.Read(make([]byte, 1)) // returns when the other side is gone
		conn.Close()
		// KDE starts its compositor again after a crash.
		for try := 1; ; try++ {
			time.Sleep(500 * time.Millisecond)
			if conn, err = net.Dial("unix", socket); err == nil {
				break
			}
			if try == 6 {
				log.Println("The desktop is gone, quitting")
				a.tray.Quit()
				return
			}
		}
	}
}

// deleteOldRecordingsHourly follows the delete_recordings_after_days setting.
func (a *App) deleteOldRecordingsHourly() {
	for {
		// With a mistake in the config the setting is not known: delete nothing.
		if cfg, err := config.Load(); err == nil {
			deleteOldRecordings(a.database, cfg.RecordingsDir, cfg.DeleteRecordingsAfterDays, time.Now())
		}
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// deleteOldRecordings deletes recordings older than the given number of days.
// Only voxt's own files, and only when their text is in the history. The texts
// stay. 0 days is off.
func deleteOldRecordings(database *db.DB, recordingsDir string, days int, now time.Time) {
	const maxDays = 100 * 365 // more would overflow the date
	if database == nil || days <= 0 || days > maxDays {
		return
	}
	paths, err := database.TranscribedRecordings()
	if err != nil {
		log.Printf("Old recordings not deleted: %v", err)
		return
	}
	limit := now.AddDate(0, 0, -days)
	for _, path := range paths {
		recorded, ok := audio.RecordedAt(path, recordingsDir)
		if !ok || !recorded.Before(limit) {
			continue
		}
		// Changed since: somebody works with it.
		if info, err := os.Stat(path); err != nil || !info.ModTime().Before(limit) {
			continue
		}
		if err := os.Remove(path); err != nil {
			log.Printf("Old recording not deleted: %v", err)
			continue
		}
		log.Printf("Deleted a recording older than %d days: %s", days, path)
		syscall.Rmdir(filepath.Dir(path)) // its day folder, only works if empty
	}
}

// retryHint ends a message about a recording that has no text.
func (a *App) retryHint(audioPath string) string {
	name := "'" + strings.ReplaceAll(audioPath, "'", `'\''`) + "'" // for a shell
	hint := " The recording is in " + name
	if a.database != nil {
		hint = " The recording is saved. To get its text, run: voxt transcribe"
		// On a full disk it may not be in the list, so voxt transcribe needs the name.
		if paths, err := a.database.Untranscribed(); err != nil || !slices.Contains(paths, audioPath) {
			hint += " " + name
		}
	}
	if audio.InMemory(audioPath) {
		hint += " (only in memory, gone when you log out)"
	}
	return hint
}

// forgetUntranscribed undoes rememberUntranscribed.
func (a *App) forgetUntranscribed(audioPath string) {
	if a.database == nil {
		return
	}
	if err := a.database.MarkTranscribed(audioPath); err != nil {
		log.Printf("Failed to mark %s as done: %v", audioPath, err)
	}
}

// transcribeQueue transcribes recordings one by one until voxt quits. What
// is left in pending then has no text yet.
func (a *App) transcribeQueue() {
	for {
		a.mu.Lock()
		next := ""
		if len(a.pending) > 0 {
			next = a.pending[0]
		}
		a.mu.Unlock()

		if next == "" {
			select {
			case <-a.ctx.Done():
				return
			case <-a.added:
			}
			continue
		}

		text, ok := a.transcribe(next)
		if !ok {
			return
		}
		a.mu.Lock()
		a.pending = a.pending[1:]
		a.updateTray()
		a.mu.Unlock()
		if text != "" {
			a.deliver(text)
		}
	}
}

func (a *App) startRecording() {
	if a.recorder == nil {
		log.Println("Recorder not available")
		a.showError("Microphone not available")
		return
	}

	log.Println("Starting recording...")

	// Start recording
	if err := a.recorder.Start(); err != nil {
		log.Printf("Recording start failed: %v", err)
		message := "Failed to start recording: " + err.Error()
		if strings.Contains(message, "failed to open audio stream") {
			message += ". Is a microphone connected? With PipeWire, voxt also needs the package pipewire-alsa."
		}
		a.showError(message)
		return
	}
	a.recording = true
	a.updateTray()
	// The beep means the microphone is on. It used to come first, and words
	// said right after the key press were lost.
	go a.playBeep("start")
}

func (a *App) stopRecording() {
	if a.recorder == nil {
		return
	}

	log.Println("Stopping recording...")

	// Stop recording before the beep, so the beep is not in the audio
	a.recording = false
	audioPath, err := a.recorder.Stop()
	if err != nil {
		log.Printf("Recording stop failed: %v", err)
		a.showError("This dictation is lost, it could not be saved: " + err.Error())
	} else {
		log.Printf("Audio saved: %s", audioPath)
		a.enqueue(audioPath)
	}
	a.updateTray()
	go a.playBeep("stop")
}

// transcribe gets the text of one recording into the history, or says why not
// and returns no text. ok is false if voxt quit first.
func (a *App) transcribe(audioPath string) (text string, ok bool) {
	// Check context before starting
	if a.ctx.Err() != nil {
		log.Println("Transcription cancelled: context done")
		return "", false
	}

	// The key may have been added or corrected in Settings since startup;
	// pick it up. Only checking for an empty key kept a mistyped one until
	// restart. The vocabulary is reread the same way.
	cfg, configErr := config.Load()
	if configErr != nil {
		log.Printf("Config not reread: %v", configErr)
		if message := configErr.Error(); message != a.configProblem && a.transcriber != nil {
			a.configProblem = message
			a.showError("Can't read " + configPathForUser() + ", so your last change is not used yet. " + message)
		}
	} else {
		a.configProblem = ""
		if cfg.GroqAPIKey != "" && cfg.GroqAPIKey != a.config.GroqAPIKey {
			a.config.GroqAPIKey = cfg.GroqAPIKey
			a.transcriber = transcribe.NewTranscriber(cfg.GroqAPIKey)
		}
		a.config.Vocabulary = cfg.Vocabulary
		a.config.Language = cfg.Language
		a.config.AutoPaste = cfg.AutoPaste
		if !cfg.AutoPaste {
			a.paster = nil // turned on again, it asks for permission again
		}
	}
	if a.transcriber != nil {
		a.transcriber.Prompt = a.config.Vocabulary
		a.transcriber.Language = a.config.Language
	}

	if a.transcriber == nil {
		log.Println("No API key configured")
		if configErr != nil {
			a.showError("Can't read " + configPathForUser() + ", " + configErr.Error() + "." + a.retryHint(audioPath))
		} else {
			a.showError("No Groq API key yet. Add it in " + configPathForUser() + "." + a.retryHint(audioPath))
		}
		return "", true
	}

	// Transcribe with context for cancellation support
	text, err := a.transcriber.TranscribeWithContext(a.ctx, audioPath)
	// Quitting cancels the request; that is not a failure to show.
	if a.ctx.Err() != nil {
		log.Println("Transcription cancelled: context done")
		return "", false
	}
	if err != nil {
		log.Printf("Transcription failed: %v", err)
		a.showError(strings.TrimSuffix(failureMessage(err), ".") + "." + a.retryHint(audioPath))
		return "", true
	}

	// Nothing said (or only noise Whisper made words from): keep the
	// clipboard as it was.
	if strings.TrimSpace(text) == "" {
		log.Println("No speech detected")
		a.forgetUntranscribed(audioPath)
		a.showError("No speech detected. Is the microphone muted?")
		return "", true
	}

	// Save to database
	if a.database != nil {
		if err := saveTranscription(a.database, text, audioPath); err != nil {
			log.Printf("Failed to save to database: %v", err)
			a.showError("Couldn't save this text in the history: " + err.Error() + "." + a.retryHint(audioPath))
		} else {
			a.forgetUntranscribed(audioPath)
		}
	}
	return text, true
}

// deliver puts a text on the clipboard, pastes it if asked to, and shows it.
func (a *App) deliver(text string) {
	if a.config.AutoPaste {
		text += " " // or the next dictation sticks to this one
	}

	// Copy to clipboard immediately
	if err := clipboard.Copy(text); err != nil {
		// Saying "Transcription Complete" here made people paste whatever
		// was on the clipboard before.
		log.Printf("Clipboard copy failed: %v", err)
		message := "Couldn't copy to the clipboard: " + err.Error() + "."
		if a.database != nil {
			message += " See: voxt history"
		}
		a.showError(message)
		return
	}
	log.Println("Text copied to clipboard")

	if a.config.AutoPaste {
		a.pasteText(text)
	}

	// Show notification
	if a.notifier != nil {
		go func() {
			if err := a.notifier.ShowTranscription(text); err != nil {
				log.Printf("Failed to show notification: %v", err)
			}
		}()
	}
}

// pasteText pastes a text that is on the clipboard into the focused window.
func (a *App) pasteText(text string) {
	fail := func(err error) {
		log.Printf("Pasting failed: %v", err)
		a.showError("Couldn't paste the text: " + err.Error() + ". It is on the clipboard.")
	}
	if a.paster == nil {
		dataDir, err := db.DataDir()
		if err != nil {
			fail(err)
			return
		}
		a.paster = paste.NewPaster(filepath.Join(dataDir, "paste-permission"))
	}
	if err := clipboard.CopyPrimary(text); err != nil {
		fail(err)
		return
	}

	// Only the desktop's permission dialog takes longer than MaxWait, and that
	// must not hold up the next recordings.
	done := make(chan struct{})
	go func(paster *paste.Paster) {
		defer close(done)
		err := paster.Paste()
		if errors.Is(err, paste.ErrLate) {
			log.Println("Pasting allowed, too late for this text")
			a.showError("Pasting is allowed now, from your next dictation on.")
			return
		}
		if err != nil {
			fail(err)
			return
		}
		log.Println("Text pasted")
	}(a.paster)
	select {
	case <-done:
	case <-a.ctx.Done():
	case <-time.After(paste.MaxWait):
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
		if err := exec.CommandContext(ctx2, "aplay", "-q", tmpPath).Run(); err != nil {
			log.Printf("No beep, neither paplay nor aplay worked: %v", err)
		}
	}
}

func (a *App) showSettings() {
	configPath, err := config.GetConfigPath()
	if err != nil {
		log.Printf("Failed to get config path: %v", err)
		return
	}
	log.Printf("Opening settings: %s", configPath)
	go func() {
		// xdg-open goes by the file type, and JSON belongs to the browser on
		// many desktops, which can't edit it.
		editor, _ := exec.Command("xdg-mime", "query", "default", "text/plain").Output()
		if name := strings.TrimSpace(string(editor)); name != "" && exec.Command("gtk-launch", name, configPath).Run() == nil {
			return
		}
		if err := exec.Command("xdg-open", configPath).Run(); err != nil {
			log.Printf("Failed to open settings: %v", err)
			a.showError("Couldn't open an editor. The settings are in " + configPath)
		}
	}()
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
	// There is no time left to transcribe, so save a recording that was still
	// going and say that it and any waiting ones have no text yet.
	var lost error
	a.mu.Lock()
	if a.recording {
		a.recording = false
		if path, err := a.recorder.Stop(); err == nil {
			log.Printf("Recording saved but not transcribed: %s", path)
			a.pending = append(a.pending, path)
			a.rememberUntranscribed(path)
		} else {
			log.Printf("Recording lost: %v", err)
			lost = err
		}
	}
	pending := a.pending
	a.mu.Unlock()
	message := ""
	if lost != nil {
		message = "voxt quit while recording and couldn't save it: " + lost.Error()
	} else if len(pending) > 0 {
		message = "voxt quit before it had the text of your last dictation." + a.retryHint(pending[len(pending)-1])
	}
	if message != "" {
		select {
		case <-a.showError(message):
		case <-time.After(time.Second):
		}
	}
	if a.recorder != nil {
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
	case "transcribe":
		return transcribeCommand(args[1:])
	case "autostart":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			fmt.Fprintln(os.Stderr, "voxt autostart: say on or off")
			return 2
		}
		if err := config.SetAutoStart(args[1] == "on"); err != nil {
			fmt.Fprintf(os.Stderr, "voxt autostart: %v\n", err)
			return 1
		}
		return 0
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

// transcribeCommand prints the text of the given audio files, or of every
// recording that has none yet.
func transcribeCommand(paths []string) int {
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "voxt transcribe: %v\n", err)
		return 1
	}
	cfg, err := config.Load()
	if err != nil {
		return fail(fmt.Errorf("%s: %w", configPathForUser(), err))
	}
	if cfg.GroqAPIKey == "" {
		return fail(fmt.Errorf("no Groq API key yet, add it in %s", configPathForUser()))
	}
	database, err := db.Init()
	if err != nil {
		return fail(err)
	}
	defer database.Close()

	if len(paths) == 0 {
		if paths, err = database.Untranscribed(); err != nil {
			return fail(err)
		}
		// Never forget one that is not there: its drive may be unplugged.
		all := len(paths)
		paths = slices.DeleteFunc(paths, func(path string) bool {
			_, err := os.Stat(path)
			return os.IsNotExist(err)
		})
		if missing := all - len(paths); missing > 0 {
			fmt.Fprintf(os.Stderr, "Skipped %d without a text: deleted, or on a drive that is not connected.\n", missing)
		} else if all == 0 {
			fmt.Fprintln(os.Stderr, "No recording is waiting for its text. See: voxt history")
		}
	}

	transcriber := transcribe.NewTranscriber(cfg.GroqAPIKey)
	transcriber.Prompt = cfg.Vocabulary
	transcriber.Language = cfg.Language
	code := 0
	for _, path := range paths {
		if err := transcribeFile(transcriber, database, path); err != nil {
			code = fail(fmt.Errorf("%s: %w", path, err))
		}
	}
	return code
}

// transcribeFile prints the text of one audio file and saves it.
func transcribeFile(transcriber *transcribe.Transcriber, database *db.DB, path string) error {
	// The history keeps the path; a relative one means nothing later.
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return errors.New("no such file")
	}
	text, err := transcriber.Transcribe(path)
	if err != nil {
		return errors.New(failureMessage(err))
	}
	if strings.TrimSpace(text) == "" {
		database.MarkTranscribed(path)
		return errors.New("no speech detected")
	}
	fmt.Println(text)
	if err := saveTranscription(database, text, path); err != nil {
		return err
	}
	return database.MarkTranscribed(path)
}

// saveTranscription puts a text and its recording in the history.
func saveTranscription(database *db.DB, text, audioPath string) error {
	// Only voxt's own recordings have a known length; for others it stays 0.
	length, _ := audio.Duration(audioPath)
	_, err := database.Save(text, audioPath, length.Milliseconds())
	return err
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
		return "Groq rejected the API key. Check it in " + configPathForUser() + "."
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests:
		return "Groq rate limit reached. Try again in " + waitTime(apiErr.RetryAfter) + "."
	case errors.As(err, &apiErr) && apiErr.StatusCode >= 500:
		return fmt.Sprintf("Groq returned an error (%d). Try again.", apiErr.StatusCode)
	case errors.As(err, &apiErr):
		// A 400 or 413 fails the same way on retry; Groq's message says why.
		return fmt.Sprintf("Groq returned an error (%d): %s", apiErr.StatusCode, apiErr.Message)
	}
	// Only dial and DNS errors mean offline; every client error is a
	// net.Error, TLS and proxy ones included. Without internet these time out
	// too, but a timeout after connecting means that Groq is slow.
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) || (errors.As(err, &opErr) && (opErr.Op == "dial" || !opErr.Timeout())) {
		return "Can't reach Groq. Check your internet connection."
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return "Groq didn't answer in time. Try again."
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
