package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// rerunBaseline runs the first step again, as on a database from before it
// kept a version.
func rerunBaseline(t *testing.T, d *DB) {
	t.Helper()
	if _, err := d.conn.Exec(`PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	if err := d.upgrade(context.Background(), filepath.Join(t.TempDir(), "x.db"), steps[:1]); err != nil {
		t.Fatal(err)
	}
}

func versionOf(t *testing.T, d *DB) (n int) {
	t.Helper()
	if err := d.conn.QueryRow(`PRAGMA user_version`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func exec(stmt string) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, stmt)
		return err
	}
}

func backupOf(path string) string { return filepath.Join(filepath.Dir(path), BackupName) }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestANewDatabaseIsCurrentAndNeedsNoCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if v := versionOf(t, d); v != len(steps) {
		t.Errorf("version = %d, want %d", v, len(steps))
	}
	if exists(backupOf(path)) {
		t.Error("an empty database was copied")
	}
}

// The copy is the database as it was, taken once, for the owner only.
func TestAnUpgradeCopiesTheDatabaseFirst(t *testing.T) {
	path := oldDatabase(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := versionOf(t, d); v != len(steps) {
		t.Errorf("version = %d, want %d", v, len(steps))
	}
	_ = d.Close()

	info, err := os.Stat(backupOf(path))
	if err != nil {
		t.Fatalf("no copy: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the copy's permissions are %v, want only its owner's", info.Mode().Perm())
	}
	if exists(backupOf(path) + ".partial") {
		t.Error("the unfinished copy was left behind")
	}
	copied, err := sql.Open("sqlite", backupOf(path))
	if err != nil {
		t.Fatal(err)
	}
	var version, downloaders int
	var definition string
	if err := copied.QueryRow(`SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM downloaders),
		(SELECT sql FROM sqlite_master WHERE name = 'downloaders')`).Scan(&version, &downloaders, &definition); err != nil {
		t.Fatal(err)
	}
	_ = copied.Close()
	if version != 0 || downloaders != 2 || strings.Contains(definition, "deluge") {
		t.Errorf("the copy isn't the old database: version %d, %d downloaders, %s", version, downloaders, definition)
	}

	// Nothing to upgrade, nothing to copy.
	if err := os.Remove(backupOf(path)); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if exists(backupOf(path)) {
		t.Error("a current database was copied")
	}
}

// Steps run once each, in order, and the last copy gives way to the next.
func TestLaterStepsRunOnceAndReplaceTheCopy(t *testing.T) {
	path := oldDatabase(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	more := append(append([]step{}, steps...),
		step{"a table", exec(`CREATE TABLE extra (n INTEGER)`)},
		step{"a row in it", exec(`INSERT INTO extra VALUES (1)`)})
	for range 2 {
		if err := d.upgrade(context.Background(), path, more); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err := d.conn.QueryRow(`SELECT count(*) FROM extra`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows, %v, want the step run once", rows, err)
	}
	if v := versionOf(t, d); v != len(more) {
		t.Errorf("version = %d, want %d", v, len(more))
	}
	copied, err := sql.Open("sqlite", backupOf(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copied.Close() }()
	var version int
	if err := copied.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != len(steps) {
		t.Errorf("the copy is of version %d, %v, want the one just before", version, err)
	}
}

// A step that fails undoes the ones before it too, so the next start
// upgrades the same database again.
func TestAFailedUpgradeLeavesTheDatabaseAsItWas(t *testing.T) {
	d := newTestDB(t)
	path := filepath.Join(t.TempDir(), "x.db")
	for name, bad := range map[string]step{
		"an error": {"a mistake", func(context.Context, *sql.Tx) error { return errors.New("no such thing") }},
		"a lost reference": {"an orphan", func(ctx context.Context, tx *sql.Tx) error {
			return exec(`INSERT INTO mappings (media_server_id, downloader_id) VALUES (98, 99)`)(ctx, tx)
		}},
		"a broken constraint": {"a bad row", exec(badRow)},
	} {
		err := d.upgrade(context.Background(), path, append(append([]step{}, steps...), step{"a table", exec(`CREATE TABLE extra (n INTEGER)`)}, bad))
		if err == nil {
			t.Fatalf("%s: the upgrade went through", name)
		}
		if name == "an error" && !strings.Contains(err.Error(), "a mistake") {
			t.Errorf("the error doesn't name the step: %v", err)
		}
		var tables int
		if err := d.conn.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'extra'`).Scan(&tables); err != nil || tables != 0 {
			t.Errorf("%s: the step before it stayed: %d, %v", name, tables, err)
		}
		if v := versionOf(t, d); v != len(steps) {
			t.Errorf("%s: version = %d, want %d still", name, v, len(steps))
		}
		var fk int
		if err := d.conn.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
			t.Errorf("%s: foreign keys are off after it: %d, %v", name, fk, err)
		}
	}
}

// badRow puts in a download client of a type its table doesn't allow.
const badRow = `PRAGMA ignore_check_constraints = ON;
	INSERT INTO downloaders (name, type, url) VALUES ('odd', 'nonsense', 'http://x');
	PRAGMA ignore_check_constraints = OFF`

// Damage already there isn't held against the upgrade: AutoThrottle ran
// with it until now.
func TestAnUpgradeGoesAheadOnADatabaseAlreadyDamaged(t *testing.T) {
	d := newTestDB(t)
	if _, err := d.conn.Exec(badRow); err != nil {
		t.Fatal(err)
	}
	if found, err := unsound(context.Background(), d.conn); err != nil || found == "" {
		t.Fatalf("the damage isn't seen to begin with: %q, %v", found, err)
	}
	more := append(append([]step{}, steps...), step{"a table", exec(`CREATE TABLE extra (n INTEGER)`)})
	if err := d.upgrade(context.Background(), filepath.Join(t.TempDir(), "x.db"), more); err != nil {
		t.Fatal(err)
	}
	if v := versionOf(t, d); v != len(more) {
		t.Errorf("version = %d, want %d", v, len(more))
	}
}

// Not being able to copy it doesn't keep AutoThrottle from starting.
func TestAnUpgradeGoesAheadWithoutACopy(t *testing.T) {
	path := oldDatabase(t)
	if err := os.MkdirAll(filepath.Join(backupOf(path)+".partial", "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if v := versionOf(t, d); v != len(steps) || exists(backupOf(path)) {
		t.Errorf("version %d, copy %v", v, exists(backupOf(path)))
	}
}

// Going back to an older AutoThrottle must work, so a database from a
// newer one opens, and keeps the version it has.
func TestADatabaseFromANewerVersionOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.conn.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if v := versionOf(t, d); v != 99 {
		t.Errorf("version = %d, want 99 kept", v)
	}
	if _, err := d.SaveDownloader(Downloader{Name: "q", Type: "qbittorrent", URL: "http://q", Enabled: true}, nil); err != nil {
		t.Error(err)
	}
}

// Rebuilding a table keeps its indexes.
func TestRebuildingATableKeepsItsIndexes(t *testing.T) {
	d := newTestDB(t)
	err := d.upgrade(context.Background(), filepath.Join(t.TempDir(), "x.db"), append(append([]step{}, steps...),
		step{"a wider table", func(ctx context.Context, tx *sql.Tx) error {
			if err := exec(`CREATE TABLE extra (id INTEGER PRIMARY KEY AUTOINCREMENT, n INTEGER); CREATE INDEX idx_extra ON extra(n); INSERT INTO extra (n) VALUES (7)`)(ctx, tx); err != nil {
				return err
			}
			return rebuildTable(ctx, tx, "extra", `id INTEGER PRIMARY KEY AUTOINCREMENT, n INTEGER CHECK (n > 0)`)
		}}))
	if err != nil {
		t.Fatal(err)
	}
	var n, indexes int
	if err := d.conn.QueryRow(`SELECT (SELECT n FROM extra), (SELECT count(*) FROM sqlite_master WHERE name = 'idx_extra')`).Scan(&n, &indexes); err != nil || n != 7 || indexes != 1 {
		t.Errorf("row %d, %d indexes, %v", n, indexes, err)
	}
}
