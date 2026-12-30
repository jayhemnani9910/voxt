package main

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jayhemnani9910/voxt/config"
)

// One recording per case; wantGone says which may be deleted.
func TestDeleteOldRecordings(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	const (
		oldDay = "2026-11-01"
		newDay = "2026-12-20"
	)
	tests := []struct {
		name     string
		file     string // under the test's folder
		hasText  bool   // in the history
		waiting  bool   // in the list of recordings without a text
		notVoxt  bool   // the content is not a voxt recording
		fresh    bool   // the file was changed today
		wantGone bool
	}{
		{name: "old with text", file: oldDay + "/audio_101500.123.wav", hasText: true, wantGone: true},
		{name: "old name without milliseconds", file: oldDay + "/audio_101500.wav", hasText: true, wantGone: true},
		{name: "new", file: newDay + "/audio_101500.123.wav", hasText: true},
		{name: "waiting or failed", file: oldDay + "/audio_111500.123.wav", waiting: true},
		{name: "with text, sent again and waiting", file: oldDay + "/audio_121500.123.wav", hasText: true, waiting: true},
		{name: "not in the history", file: oldDay + "/audio_131500.123.wav"},
		{name: "the user's own file", file: oldDay + "/interview.wav", hasText: true},
		{name: "the user's own file outside a day folder", file: "music/audio_101500.wav", hasText: true},
		{name: "voxt's name, other content", file: oldDay + "/audio_141500.123.wav", hasText: true, notVoxt: true},
		{name: "old name, changed today", file: oldDay + "/audio_151500.123.wav", hasText: true, fresh: true},
	}

	a := testApp(t, &flakyGroq{})
	dir := t.TempDir()
	for _, tt := range tests {
		path := filepath.Join(dir, tt.file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if tt.notVoxt {
			if err := os.WriteFile(path, make([]byte, 5000), 0600); err != nil {
				t.Fatal(err)
			}
		} else {
			writeWAV(t, path)
		}
		changed := now.AddDate(0, 0, -45)
		if tt.fresh {
			changed = now
		}
		if err := os.Chtimes(path, changed, changed); err != nil {
			t.Fatal(err)
		}
		if tt.hasText {
			if _, err := a.database.Save("text", path, 1000); err != nil {
				t.Fatal(err)
			}
		}
		if tt.waiting {
			a.rememberUntranscribed(path)
		}
	}
	exists := func(file string) bool {
		_, err := os.Lstat(filepath.Join(dir, file))
		return err == nil
	}

	// Off, and numbers that make no sense, delete nothing.
	for _, days := range []int{0, -1, math.MinInt, math.MaxInt} {
		deleteOldRecordings(a.database, dir, days, now)
	}
	for shift := 20; shift < 63; shift++ { // some of these overflow to a date in the future
		deleteOldRecordings(a.database, dir, 1<<shift, now)
	}
	for _, tt := range tests {
		if !exists(tt.file) {
			t.Fatalf("%s: deleted while the setting is off", tt.name)
		}
	}

	deleteOldRecordings(a.database, dir, 30, now)
	for _, tt := range tests {
		if gone := !exists(tt.file); gone != tt.wantGone {
			t.Errorf("%s: gone = %v, want %v", tt.name, gone, tt.wantGone)
		}
	}
	if list, err := a.database.Recent(100); err != nil || len(list) != 8 {
		t.Errorf("history has %d texts, %v, want all 8", len(list), err)
	}
}

func TestDeleteOldRecordingsLeavesLinksAlone(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	a := testApp(t, &flakyGroq{})
	dir := t.TempDir()
	target := writeWAV(t, filepath.Join(dir, "precious.wav"))
	old := now.AddDate(0, 0, -45)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "2026-11-01", "audio_101500.wav")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := a.database.Save("text", link, 1000); err != nil {
		t.Fatal(err)
	}
	deleteOldRecordings(a.database, dir, 30, now)
	for _, path := range []string{target, link} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestDeleteOldRecordingsNeedsTheLists(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	a := testApp(t, &flakyGroq{})
	day := mkday(t, "2026-11-01")
	dir := filepath.Dir(day)
	path := writeWAV(t, filepath.Join(day, "audio_101500.wav"))
	old := now.AddDate(0, 0, -45)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := a.database.Save("text", path, 1000); err != nil {
		t.Fatal(err)
	}
	deleteOldRecordings(nil, dir, 30, now)
	a.database.Close() // now neither list can be read
	deleteOldRecordings(a.database, dir, 30, now)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("deleted without knowing what still waits: %v", err)
	}
}

// A backup, or another program's file, that went through voxt transcribe is in
// the history too.
func TestDeleteOldRecordingsOnlyInVoxtsFolders(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	a := testApp(t, &flakyGroq{})
	home := os.Getenv("HOME")
	const name = "2026-11-01/audio_101500.123.wav"
	wantGone := map[string]bool{
		filepath.Join(home, "recordings", name):                   true,
		filepath.Join(home, ".local/share/voxt/recordings", name): true,
		filepath.Join(home, "backup", name):                       false,
		filepath.Join(home, "recordings/backup", name):            false,
		filepath.Join(home, "recordings-old", name):               false,
	}
	old := now.AddDate(0, 0, -45)
	for path := range wantGone {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		writeWAV(t, path)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		if _, err := a.database.Save("text", path, 1000); err != nil {
			t.Fatal(err)
		}
	}
	deleteOldRecordings(a.database, filepath.Join(home, "recordings"), 30, now)
	for path, want := range wantGone {
		if _, err := os.Stat(path); os.IsNotExist(err) != want {
			t.Errorf("%s: gone = %v, want %v", path, !want, want)
		}
	}
}

// Moved to an archive, with a link in its place: the archive is not voxt's.
func TestDeleteOldRecordingsNotThroughALinkedDay(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	a := testApp(t, &flakyGroq{})
	day := mkday(t, "2026-11-01")
	archived := writeWAV(t, filepath.Join(day, "audio_101500.wav"))
	old := now.AddDate(0, 0, -45)
	if err := os.Chtimes(archived, old, old); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(day, filepath.Join(dir, "2026-11-01")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.database.Save("text", filepath.Join(dir, "2026-11-01", "audio_101500.wav"), 1000); err != nil {
		t.Fatal(err)
	}
	deleteOldRecordings(a.database, dir, 30, now)
	if _, err := os.Stat(archived); err != nil {
		t.Errorf("deleted from the archive: %v", err)
	}
}

// recordings_dir may be relative; the history has full paths.
func TestDeleteOldRecordingsInARelativeFolder(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	a := testApp(t, &flakyGroq{})
	day := mkday(t, "2026-11-01")
	t.Chdir(filepath.Dir(filepath.Dir(day)))
	path := writeWAV(t, filepath.Join(day, "audio_101500.wav"))
	old := now.AddDate(0, 0, -45)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := a.database.Save("text", path, 1000); err != nil {
		t.Fatal(err)
	}
	deleteOldRecordings(a.database, "./"+filepath.Base(filepath.Dir(day))+"/", 30, now)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("not deleted: %v", err)
	}
}

// mkday makes a day folder like the recorder's.
func mkday(t *testing.T, day string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), day)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNothingIsDeletedByDefault(t *testing.T) {
	if days := config.DefaultConfig().DeleteRecordingsAfterDays; days != 0 {
		t.Errorf("default is %d days, want 0, which is off", days)
	}
}
