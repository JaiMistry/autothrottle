package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// A database from before the audio setting gains it on open, off, with
// its media servers otherwise untouched.
func TestOpenAddsTheAudioSettingOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Without the line ending: a Windows checkout has CRLFs.
	column := "skip_audio_playback INTEGER NOT NULL DEFAULT 0,"
	old := strings.Replace(baselineSQL, column, "", 1)
	if old == baselineSQL {
		t.Fatal("schema.sql's media_servers columns changed; update this test")
	}
	for _, stmt := range []string{
		old,
		`INSERT INTO media_servers (id, name, type, url, credential_encrypted, skip_local_playback) VALUES (1, 'Plex', 'plex', 'http://plex', 'x', 1)`,
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = conn.Close()

	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	ms, err := d.GetMediaServer(1)
	if err != nil {
		t.Fatal(err)
	}
	if ms.SkipAudioPlayback || !ms.SkipLocalPlayback || ms.Name != "Plex" {
		t.Fatalf("after the upgrade: %+v", ms)
	}

	ms.SkipAudioPlayback = true
	if err := d.UpdateMediaServer(ms); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.GetMediaServer(1); !got.SkipAudioPlayback {
		t.Error("the audio setting didn't save")
	}
	// Opening again finds the column already there.
	_ = d.Close()
	d, err = Open(path)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
}
