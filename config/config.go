package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
)

var configMutex sync.RWMutex

// Config represents the application configuration
type Config struct {
	GroqAPIKey    string `json:"groq_api_key"`
	Hotkey        string `json:"hotkey"`
	RecordingsDir string `json:"recordings_dir"`
	// Vocabulary is sent to Whisper as its prompt: names and terms to spell
	// right, comma separated.
	Vocabulary string `json:"vocabulary"`
	// Language is a code like "en" or "gu". Empty lets Whisper detect it.
	Language string `json:"language"`
	// AutoPaste also pastes the text into the focused window.
	AutoPaste bool `json:"auto_paste"`
	// DeleteRecordingsAfterDays deletes older recordings that have their text.
	// 0 keeps them all.
	DeleteRecordingsAfterDays int `json:"delete_recordings_after_days"`
}

// DefaultConfig returns a Config with default values
func DefaultConfig() *Config {
	return &Config{
		GroqAPIKey:    "",
		Hotkey:        "F9",
		RecordingsDir: "~/recordings",
	}
}

// desktopExecEscaper escapes a path for a quoted Exec= value (desktop entry spec).
var desktopExecEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)

// Load reads the configuration from ~/.config/voxt/config.json
// If the file doesn't exist, it creates a default config file
func Load() (*Config, error) {
	configPath, err := getConfigPath()
	if err != nil {
		return nil, err
	}

	// Check if config file exists. Not under the read lock: Save takes the
	// write lock on the same mutex, so saving the default here deadlocked.
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Create default config
		cfg := DefaultConfig()
		if err := cfg.Save(); err != nil {
			return nil, err
		}
		return cfg, nil
	}

	// Read existing config
	configMutex.RLock()
	data, err := os.ReadFile(configPath)
	configMutex.RUnlock()
	if err != nil {
		return nil, err
	}

	// Written by hand, it can be readable by others, and it holds the key.
	if info, err := os.Stat(configPath); err == nil && info.Mode().Perm()&0077 != 0 {
		if err := os.Chmod(configPath, 0600); err != nil {
			log.Printf("Others can read %s: %v", configPath, err)
		}
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, describeJSONError(data, err)
	}

	// Apply defaults for any missing fields
	if cfg.Hotkey == "" {
		cfg.Hotkey = "F9"
	}

	if cfg.RecordingsDir == "" {
		cfg.RecordingsDir = DefaultConfig().RecordingsDir
	}
	// A key pasted with a space or line break is not a valid header
	cfg.GroqAPIKey = strings.TrimSpace(cfg.GroqAPIKey)

	// Expand ~ in RecordingsDir
	cfg.RecordingsDir = ExpandPath(cfg.RecordingsDir)

	return cfg, nil
}

// describeJSONError adds the line of a mistake in the config file, which
// people edit by hand.
func describeJSONError(data []byte, err error) error {
	var offset int64
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntaxErr):
		// Counts the character that is wrong, which can be the line break
		offset = max(syntaxErr.Offset-1, 0)
	case errors.As(err, &typeErr):
		offset = typeErr.Offset
	default:
		return err
	}
	offset = min(offset, int64(len(data)))
	line := 1 + bytes.Count(data[:offset], []byte("\n"))
	if typeErr != nil {
		want := map[reflect.Kind]string{reflect.String: "text in quotes", reflect.Bool: "true or false, without quotes", reflect.Int: "a whole number, without quotes"}[typeErr.Type.Kind()]
		if want != "" {
			return fmt.Errorf("line %d: %s has to be %s", line, typeErr.Field, want)
		}
	}
	return fmt.Errorf("line %d: %w", line, err)
}

// Save writes the configuration to ~/.config/voxt/config.json
// Uses 0600 permissions since config contains API key
func (c *Config) Save() error {
	configMutex.Lock()
	defer configMutex.Unlock()

	configPath, err := getConfigPath()
	if err != nil {
		return err
	}

	// Create config directory if it doesn't exist
	configDir := filepath.Dir(configPath)
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return err
	}

	// Marshal config to JSON with indentation
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}

	// Write to file with restricted permissions (contains API key)
	return os.WriteFile(configPath, data, 0600)
}

// getConfigPath returns the full path to the config file
func getConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "voxt", "config.json"), nil
}

// GetConfigPath returns the config file path (public version)
func GetConfigPath() (string, error) {
	return getConfigPath()
}

// ExpandPath expands ~ to the user's home directory
func ExpandPath(path string) string {
	if len(path) == 0 || path[0] != '~' {
		return filepath.Clean(path)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Clean(path)
	}

	if len(path) == 1 {
		return filepath.Clean(home)
	}

	if path[1] == '/' || path[1] == filepath.Separator {
		return filepath.Clean(filepath.Join(home, path[2:]))
	}

	return filepath.Clean(path)
}

// SetAutoStart adds or removes the desktop file that starts voxt on login
func SetAutoStart(enabled bool) error {
	autostartFile, err := getAutostartPath()
	if err != nil {
		return err
	}

	if !enabled {
		if err := os.Remove(autostartFile); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}

	// Create autostart directory if it doesn't exist
	if err := os.MkdirAll(filepath.Dir(autostartFile), 0755); err != nil {
		return err
	}

	// Get executable path
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}
	execPath, err = filepath.EvalSymlinks(execPath)
	if err != nil {
		return fmt.Errorf("failed to resolve executable path: %w", err)
	}

	// Create desktop file
	desktopContent := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Voxt
Exec="%s"
Hidden=false
X-GNOME-Autostart-enabled=true
`, desktopExecEscaper.Replace(execPath))
	return os.WriteFile(autostartFile, []byte(desktopContent), 0644)
}

// getAutostartPath returns the path to the autostart desktop file
func getAutostartPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "autostart", "voxt.desktop"), nil
}
