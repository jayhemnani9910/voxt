# voxt

![Walkthrough of voxt: a real first run in a container, the code path a recording takes, the Llama prompt examples, and the transcription tests passing against a fake Groq](docs/demo.gif)

Press a hotkey on Linux, speak, and the text lands on your clipboard.

```bash
sudo apt install -y git golang-go gcc pkg-config portaudio19-dev && go install github.com/jayhemnani9910/voxt@latest
```

[![CI](https://github.com/jayhemnani9910/voxt/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/jayhemnani9910/voxt/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

The GIF is a walkthrough, not a recording of live dictation. A live run needs a microphone and a Groq key.

## Setup

The install line puts the binary in `~/go/bin`. If your shell can't find `voxt`, add that folder to your `PATH`, then open a new terminal:

```bash
echo 'export PATH="$PATH:$HOME/go/bin"' >> ~/.bashrc
```

It needs Go 1.21 or newer; versions before 1.24 download 1.24 by themselves. Debian 12 has 1.19; install `golang-go` from bookworm-backports there. If voxt finds no microphone on a PipeWire desktop, install `pipewire-alsa`.

voxt reads the hotkey directly from `/dev/input`, so for the built-in hotkey your user has to be in the `input` group (or skip it and use a desktop shortcut, see [Usage](#usage)). Log out and back in after this, and if voxt still says that it has no permission, restart the computer:

```bash
sudo usermod -a -G input $USER
```

Run `voxt` once. It writes `~/.config/voxt/config.json`. Get a key from [console.groq.com](https://console.groq.com) and put it in that file:

```json
{
  "groq_api_key": "your-key-here",
  "hotkey": "F9",
  "recordings_dir": "~/recordings",
  "vocabulary": "Voxt, Groq, PortAudio",
  "language": "",
  "auto_paste": false
}
```

`vocabulary` is optional: names and terms Whisper should spell your way, comma separated. It's sent with each recording, cut to 896 bytes to stay under Whisper's prompt limit.

`language` is optional too: a code like `en`, `hi` or `gu` when Whisper keeps guessing wrong, which it does on short clips. Empty means it detects the language.

The key is picked up on your next recording, so you don't have to restart. A changed hotkey or recordings folder needs a restart. If the file isn't valid JSON, voxt tells you the line. A misspelled setting name is ignored.

## Usage

1. Run `voxt`. A green icon shows up in the tray. Closing the terminal quits voxt; to start it without one, see `voxt autostart on` below.
2. Press F9. The beep means the microphone is on, and the icon turns red.
3. Speak.
4. Press F9 again. You hear a beep and the icon turns green.
5. When the transcription is back, the text is on your clipboard and a notification shows it for 3 seconds.

With `"auto_paste": true` in the config, voxt also pastes the text where your cursor is. GNOME and KDE ask for permission the first time: on GNOME turn on "Allow Remote Interaction" before you press Share, on KDE press Allow. If you take longer than 3 seconds to answer, voxt pastes from the next dictation on. GNOME before 45 and Plasma 5, as in Debian 12 and Ubuntu 22.04, can't remember the answer and ask at every dictation, so leave it off there. KDE also shows a "Remote Control Started" notification for each paste, which you can turn off in its notification settings. Sway needs the package `wtype`. On X11 desktops leave it off; voxt can't paste there.

You don't have to wait for step 5 to dictate again. Recordings are transcribed one at a time, in order.

The tray menu can start and stop a recording too. Settings opens the config file.

If Groq can't be reached, or voxt quits or crashes before it has the text, the recording is still saved. When voxt says so, run `voxt transcribe`: it goes through every recording that has no text yet and prints the texts; `voxt transcribe file.wav` takes any audio file Groq reads.

`voxt autostart on` starts voxt when you log in, on desktops like GNOME and KDE. On sway, put `exec ~/go/bin/voxt` in your config instead.

Stock GNOME has no tray. voxt says so once; install the AppIndicator extension to see the icon. It works without it: use the hotkey, and quit with `pkill -x voxt`. On X11 the tray has to support StatusNotifier icons.

`voxt history` prints your last 20 transcriptions, and `voxt history 50` the last 50.

F1 to F12, Pause, ScrollLock and Insert work as the hotkey. The app in front gets the key press too, so pick one it doesn't use. It is ignored while Ctrl, Shift, Alt or Super is held, so shortcuts like Ctrl+F9 in other apps don't start a recording. Keyboards you plug in later work too.

You can also toggle recording with a signal, for example from a shortcut in your desktop's keyboard settings. This works without the `input` group:

```bash
pkill -USR1 -x voxt
```

Then set `"hotkey": "none"` in the config. Otherwise voxt says at every start that its own hotkey doesn't work, or, if both use the same key, they start and stop the recording at once.

Presses less than 0.7 seconds apart count as one, so holding the key does no harm.

Only one voxt runs at a time; a second one exits with "already running".

## How it works

1. PortAudio records 16 kHz mono from your default mic, for up to 10 minutes.
2. The audio is saved as a WAV in `~/recordings/YYYY-MM-DD/`, or in `~/.local/share/voxt/recordings/` when that folder can't be written to. With a full disk it stays in memory until you log out.
3. The WAV goes to Groq's `whisper-large-v3`, which detects the language. Parts Whisper scores as likely silence with low confidence are dropped, so noise rarely turns into "Thank you for watching". If nothing is left, the clipboard stays as it was.
4. If Whisper heard Hindi, Gujarati or Urdu, or the text has non-Latin letters, it goes to Groq's `openai/gpt-oss-20b`, which romanizes it and adds an English translation after a `---` line. English and other Latin-script text skips this step.
5. If that call fails, you get the Whisper text as it is, and the log says why. The log is in the terminal voxt was started from, or in `journalctl --user` when the desktop started it.
6. The result goes into a SQLite history and onto the clipboard.

Example from the prompt in `transcribe/groq.go`:

```
kem cho bhai
---
How are you brother
```

Auto-paste presses Shift+Insert, through `wtype` or the desktop portal, with the text in both the clipboard and the primary selection.

The hotkey uses evdev, so it works on Wayland as well as X11. So does the clipboard, with nothing else to install. voxt holds the text, so paste before you quit it.

## Privacy

Your audio and its transcript are sent to Groq. Nothing else leaves your machine.

Recordings and history stay on disk until you delete them. To have voxt delete old recordings, set `"delete_recordings_after_days": 30` in the config, with the number of days you want; `0` or no such line keeps them all. It deletes only files voxt recorded itself, in its current recordings folder or in `~/.local/share/voxt/recordings`, and whose text is in the history. The texts stay, and a recording that has no text yet is never deleted. Recordings, history and the config file are readable only by your user. The app logs the length of a transcription, not its text.

## Files

| File | Location |
|------|----------|
| Config | `~/.config/voxt/config.json` |
| History | `~/.local/share/voxt/history.db` |
| Permission to paste | `~/.local/share/voxt/paste-permission` |
| Recordings | `~/recordings/YYYY-MM-DD/audio_HHMMSS.mmm.wav` |

## Update and uninstall

To update, quit voxt, run the install line again and start voxt. Then check with `voxt version`: if you once installed it another way, for example with `make install-user`, your shell may still start that old copy. `type -a voxt` lists them all; delete the old one, and run `voxt autostart on` again if voxt starts at login. Coming from 0.1.0, quit it first: 0.2.0 can't see that it is running. Recordings that failed under 0.1.0 are not on the list of `voxt transcribe`; give it those files by name.

To uninstall, quit voxt, run `voxt autostart off`, and delete `~/go/bin/voxt` and what you don't want to keep from the table above. After `make install` it's `make uninstall`, for the .deb `sudo apt remove voxt`, and the tarball puts voxt in `/usr/local/bin`.

## Other distros

Fedora:

```bash
sudo dnf install -y git golang gcc pkgconf-pkg-config portaudio-devel && go install github.com/jayhemnani9910/voxt@latest
```

Arch:

```bash
sudo pacman -S --needed git go gcc pkgconf portaudio && go install github.com/jayhemnani9910/voxt@latest
```

## Building from source

```bash
git clone https://github.com/jayhemnani9910/voxt.git
cd voxt
make check      # verify system libraries
make build      # build ./voxt
make test       # run the tests
make install    # copy to /usr/local/bin, asks for sudo
make autostart  # start on login, expects the /usr/local/bin copy (or use voxt autostart on)
make help       # list the main targets
```

See [CONTRIBUTING.md](CONTRIBUTING.md) to work on it.

## Built on

PortAudio through [gordonklaus/portaudio](https://github.com/gordonklaus/portaudio), [fyne-io/systray](https://github.com/fyne-io/systray), [esiqveland/notify](https://github.com/esiqveland/notify) over DBus, [mattn/go-sqlite3](https://github.com/mattn/go-sqlite3) and [golang.design/x/clipboard](https://github.com/golang-design/clipboard).

## License

[MIT](LICENSE)
