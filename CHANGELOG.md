# Changelog

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## 0.2.0

### Added

- Demo GIF, MIT license file, CI, tests, contributing guide, issue and PR templates, this changelog.
- `voxt history [N]` prints recent transcriptions.
- `pkill -USR1 -x voxt` toggles recording, for desktop shortcuts without the `input` group.
- A notification when the hotkey can't start.
- `"hotkey": "none"` turns the built-in hotkey off. Only one voxt runs at a time.
- A notice, once, when there is no system tray to show the icon.
- `vocabulary` setting, sent to Whisper so names come back spelled right.
- `voxt transcribe [file...]` gets the text of every recording that has none yet, or of any audio file.
- `delete_recordings_after_days` setting, off by default.
- `auto_paste` setting: pastes the text into the focused window on GNOME, KDE and sway.
- `language` setting, for when Whisper guesses wrong.
- Pause, ScrollLock and Insert as hotkeys.
- `voxt autostart on` and `off`.
- The tray menu starts and stops a recording.
- The history keeps the length of each recording.
- `voxt version`. The Makefile takes the version from git.

### Changed

- The module path is now `github.com/jayhemnani9910/voxt`, so `go install` works.
- README rewritten.
- Whisper text that is likely silence with low confidence is dropped. A recording with no speech leaves the clipboard alone.
- A corrected API key is picked up on the next recording, not only a missing one.
- Why the formatting call failed is logged.
- Failure notifications say why: bad key, rate limit, timeout or no network. A missing key is reported at start.
- The hotkey is ignored while Ctrl, Shift, Alt or Super is held.
- CI runs the tests with the race detector.
- Updated go-sqlite3, dbus, notify, portaudio and the CI actions.
- Formatting uses `openai/gpt-oss-20b`. Groq shut down `llama-3.1-8b-instant` on the free and developer tiers on 2026-08-16.
- Only Hindi, Gujarati, Urdu or non-Latin text goes to the format model. English skips the second call.
- The tray uses fyne-io/systray, which talks DBus directly. Building no longer needs libayatana-appindicator3-dev.
- The clipboard library speaks Wayland and X11 itself. wl-clipboard and libX11 are no longer needed. Building needs Go 1.24, which Go 1.21 and later download by themselves. On Wayland the text leaves the clipboard when voxt quits.

### Fixed

- The hotkey during a transcription did nothing. It now starts the next recording, and recordings are transcribed in order.
- The hotkey works with keyboards that are plugged in, or wake up, after voxt started.
- Words said right after the key press were lost, because the microphone started after the beep.
- A second recording within the same second no longer replaces the first.
- The deb from `make deb` installs to `/usr/bin`, names its maintainer and pulls in what the beeps need.
- A recordings folder that can't be written to lost the dictation. voxt now says so at start and saves in `~/.local/share/voxt/recordings`.
- A connection that died, say by changing Wi-Fi, held up every dictation for 5 minutes. voxt now tries again on a new one.
- With a full disk the dictation was lost. It is now kept in memory and transcribed.
- A crash or a power cut while recording loses the last second or two, not everything you said. At the next start voxt says which recordings have no text yet.
- On sway and X11 window managers, voxt went on running, and recording, after you logged out.
- voxt crashed at the next dictation when the session bus was gone.
- When the only microphone went away while recording, the next dictation crashed voxt.
- A history that can't be opened, and a microphone that goes away while recording, are explained.
- Notifications go away by themselves on sway and other desktops that keep to the time voxt asks for.
- Settings opens your text editor, not the browser.
- When the format model gives no translation, or refuses, the text from Whisper stays above its reply.
- Holding a desktop shortcut down no longer stops the recording it started.
- At the 10 minute cap you hear the stop beep and are told that the text is on the way.
- A mistake made in the config file while voxt runs is shown.
- A microphone or sound server that appears after voxt started is found.
- Copying no longer takes the focus on GNOME, or hangs there. A .deb or tarball build can copy on X11.
- A retry after a busy answer sends the audio again; it used to send an empty request (#7, by Enes Kartal).
- When Groq asks to wait for minutes, voxt says how long instead of looking stuck. All tries together take at most 5 minutes, not 20.
- The first dictation after the laptop slept no longer waits on a dead connection.
- A formatted reply that was cut off no longer replaces the whole text.
- A mistake in the config file is shown with its line. It used to say that the API key was missing.
- Quitting says when a recording has no text yet, and closing the terminal saves it.
- A slow notification service at login no longer blocks voxt.
- `<` and `&` show up in notifications as spoken.
- Ctrl+C and SIGTERM run cleanup and save a recording in progress.
- Saving a long recording took seconds; a 10 minute one now takes about 30 ms.
- A short audio input overflow no longer ends the recording.
- A recording is saved even if the audio stream fails to stop, e.g. after a USB mic is unplugged.
- A failed clipboard copy no longer says "Transcription Complete", and voxt no longer writes to an X11 clipboard that failed to start (it could panic).
- `make assets` works again, and `make build` no longer runs `go mod tidy`.
- Quitting during a transcription no longer shows a "Can't reach Groq" error.
- A shortcut pressed while voxt starts no longer kills it, and a second Ctrl+C quits even if cleanup hangs.
- Ctrl held on one keyboard and the hotkey pressed on another counts as a combo.
- Groq errors that won't go away on retry (400, 413) show Groq's message; TLS and proxy errors no longer say "no internet".
- Chinese, Japanese and Thai text no longer gets spaces added between Whisper segments.
- With no `XDG_RUNTIME_DIR`, the lock file in /tmp is per user. `make deb` works without a git tag.
- Quitting with no DBus session bus, or while a transcription finishes, no longer crashes the tray.

### Removed

- `AGENTS.md` and `AGENT.md`.
- The config fields `language_mode`, `overlay_x`, `overlay_y` and `auto_start`, which did nothing. Old config files still load.

## 2026-10-07

### Fixed

- First run no longer deadlocks while saving the default config.
- After a device error or the 10 minute cap, the recorder stops, saves and transcribes what it captured. Later recordings used to fail with "already recording".
- Quit no longer hangs on the hotkey listener.
- The stop beep is no longer in the recording.
- A failed `xdg-open` and a failed X11 clipboard write are now reported.
- An empty Llama reply keeps the Whisper text, and empty transcripts skip Llama.

### Changed

- An API key added in Settings is picked up without a restart.
- Recordings and history are readable only by the owner.
- Logs hold the length of a transcription, not its text.
- The autostart `Exec` path is quoted.

### Removed

- Unused `GetSupportedKeys`, `CheckPermissions`, `Tray.SetOnQuit`, `Tray.Quit` and `Notifier.ShowInfo`.

## 2026-02-04

### Added

- First version: F9 hotkey over evdev, PortAudio recording to WAV, Groq Whisper transcription, Llama formatting, clipboard copy, desktop notifications, tray icon, SQLite history.
