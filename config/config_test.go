package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCreatesDefaultOnFirstRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hotkey != "F9" {
		t.Errorf("Hotkey = %q, want F9", cfg.Hotkey)
	}

	// The file holds the API key, so only the owner may read it.
	info, err := os.Stat(filepath.Join(home, ".config", "voxt", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("config mode = %o, want 600", perm)
	}
}

func TestLoadReadsExistingFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := filepath.Join(home, ".config", "voxt", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	data := `{"groq_api_key": "test", "recordings_dir": "~/clips"}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GroqAPIKey != "test" {
		t.Errorf("GroqAPIKey = %q, want test", cfg.GroqAPIKey)
	}
	if want := filepath.Join(home, "clips"); cfg.RecordingsDir != want {
		t.Errorf("RecordingsDir = %q, want %q", cfg.RecordingsDir, want)
	}
	if cfg.Hotkey != "F9" {
		t.Errorf("missing hotkey should default to F9, got %q", cfg.Hotkey)
	}
}

func TestLoadReadsVocabulary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := filepath.Join(home, ".config", "voxt", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"vocabulary": "Voxt, Groq"}`), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Vocabulary != "Voxt, Groq" {
		t.Errorf("Vocabulary = %q", cfg.Vocabulary)
	}
}

func TestLoadIgnoresRemovedFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := filepath.Join(home, ".config", "voxt", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	// Written by voxt before these three were removed.
	data := `{"groq_api_key": "test", "hotkey": "F8", "language_mode": "romanized", "overlay_x": -1, "overlay_y": -1}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GroqAPIKey != "test" || cfg.Hotkey != "F8" {
		t.Errorf("old config read as %+v", cfg)
	}
}

func writeConfig(t *testing.T, data string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".config", "voxt", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSaysWhichLineIsBroken(t *testing.T) {
	tests := []struct{ name, data, want string }{
		{"missing comma", "{\n  \"groq_api_key\": \"k\"\n  \"hotkey\": \"F9\"\n}", "line 3"},
		{"missing quote", "{\n  \"groq_api_key\": \"k,\n  \"hotkey\": \"F9\"\n}", "line 2"},
		{"wrong type", "{\n  \"hotkey\": 9\n}", "line 2"},
		{"quoted bool", "{\n  \"auto_paste\": \"true\"\n}", "line 2: auto_paste has to be true or false"},
		{"empty file", "", "line 1"},
	}
	for _, tt := range tests {
		writeConfig(t, tt.data)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to name %s", tt.name, err, tt.want)
		}
	}
}

func TestLoadCleansUpValues(t *testing.T) {
	writeConfig(t, `{"groq_api_key": " key\n", "recordings_dir": ""}`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GroqAPIKey != "key" {
		t.Errorf("GroqAPIKey = %q, want it trimmed", cfg.GroqAPIKey)
	}
	if want := filepath.Join(os.Getenv("HOME"), "recordings"); cfg.RecordingsDir != want {
		t.Errorf("RecordingsDir = %q, want %q", cfg.RecordingsDir, want)
	}
}

func TestSetAutoStart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".config", "autostart", "voxt.desktop")

	if err := SetAutoStart(false); err != nil {
		t.Errorf("off without a file: %v", err)
	}
	if err := SetAutoStart(true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `Exec="`+exe+`"`) {
		t.Errorf("desktop file starts something else:\n%s", data)
	}
	if err := SetAutoStart(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("desktop file is still there: %v", err)
	}
}

func TestLoadHidesAHandWrittenKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".config", "voxt", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"groq_api_key":"k"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("mode %o, want 600", perm)
	}
}
