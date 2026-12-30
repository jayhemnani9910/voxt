package db

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Transcription represents a stored transcription record
type Transcription struct {
	ID         int64
	Timestamp  time.Time
	Text       string
	AudioPath  string
	DurationMS int64
}

// DB handles SQLite database operations for transcription history
type DB struct {
	conn *sql.DB
	path string
}

// Init creates and initializes the database
func Init() (*DB, error) {
	// Create data directory
	dataDir, err := DataDir()
	if err != nil {
		return nil, err
	}

	// Owner-only: the history holds every transcription.
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}
	// An early voxt made it readable for everybody.
	if err := os.Chmod(dataDir, 0700); err != nil {
		log.Printf("Others may be able to read %s: %v", dataDir, err)
	}

	dbPath := filepath.Join(dataDir, "history.db")

	conn, err := sql.Open("sqlite3", dbPath+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	conn.SetMaxOpenConns(25)
	// The user may delete the file to clear the history. A connection that
	// stays open would go on writing into the deleted one, without an error.
	conn.SetMaxIdleConns(0)

	db := &DB{conn: conn, path: dbPath}

	if err := db.migrate(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to migrate database: %w", err)
	}

	return db, nil
}

// DataDir returns ~/.local/share/voxt
func DataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "voxt"), nil
}

// migrate creates the database schema. Writes call it too, in case the file
// was deleted while voxt runs.
func (db *DB) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS transcriptions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		text TEXT NOT NULL,
		audio_path TEXT,
		duration_ms INTEGER
	);
	CREATE INDEX IF NOT EXISTS idx_timestamp ON transcriptions(timestamp DESC);
	CREATE INDEX IF NOT EXISTS idx_text ON transcriptions(text);
	CREATE TABLE IF NOT EXISTS untranscribed (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		audio_path TEXT NOT NULL UNIQUE
	);
	`

	_, err := db.conn.Exec(schema)
	return err
}

// Save stores a new transcription record
func (db *DB) Save(text, audioPath string, durationMS int64) (*Transcription, error) {
	if err := db.migrate(); err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	tx, err := db.conn.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.Exec(
		"INSERT INTO transcriptions (text, audio_path, duration_ms) VALUES (?, ?, ?)",
		text, audioPath, durationMS,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to save transcription: %w", err)
	}

	id, err := result.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("failed to get insert ID: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction: %w", err)
	}

	return &Transcription{
		ID:         id,
		Timestamp:  time.Now(),
		Text:       text,
		AudioPath:  audioPath,
		DurationMS: durationMS,
	}, nil
}

// Recent returns up to limit transcriptions, newest first
func (db *DB) Recent(limit int) ([]Transcription, error) {
	rows, err := db.conn.Query(
		"SELECT id, timestamp, text, COALESCE(audio_path, ''), COALESCE(duration_ms, 0) FROM transcriptions ORDER BY id DESC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read history: %w", err)
	}
	defer rows.Close()

	var list []Transcription
	for rows.Next() {
		var t Transcription
		if err := rows.Scan(&t.ID, &t.Timestamp, &t.Text, &t.AudioPath, &t.DurationMS); err != nil {
			return nil, fmt.Errorf("failed to read history: %w", err)
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// AddUntranscribed notes a recording that has no text yet
func (db *DB) AddUntranscribed(audioPath string) error {
	if err := db.migrate(); err != nil {
		return err
	}
	_, err := db.conn.Exec("INSERT OR IGNORE INTO untranscribed (audio_path) VALUES (?)", audioPath)
	return err
}

// MarkTranscribed removes a recording from the untranscribed ones
func (db *DB) MarkTranscribed(audioPath string) error {
	_, err := db.conn.Exec("DELETE FROM untranscribed WHERE audio_path = ?", audioPath)
	return err
}

// Untranscribed returns the recordings that have no text yet, oldest first
func (db *DB) Untranscribed() ([]string, error) {
	return db.paths("SELECT audio_path FROM untranscribed ORDER BY id")
}

// paths runs a query for audio paths
func (db *DB) paths(query string) ([]string, error) {
	rows, err := db.conn.Query(query)
	if err != nil {
		return nil, fmt.Errorf("failed to read the list of recordings: %w", err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("failed to read the list of recordings: %w", err)
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

// TranscribedRecordings returns the audio files that have their text in the
// history and are not waiting for one.
func (db *DB) TranscribedRecordings() ([]string, error) {
	return db.paths("SELECT DISTINCT audio_path FROM transcriptions WHERE audio_path != '' AND audio_path NOT IN (SELECT audio_path FROM untranscribed)")
}

// Close closes the database connection
func (db *DB) Close() error {
	if db.conn != nil {
		return db.conn.Close()
	}
	return nil
}
