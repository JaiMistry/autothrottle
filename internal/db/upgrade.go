package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// baselineSQL is every table as v1.2.2 had them. It is frozen: a change
// since is a step of its own below.
//
//go:embed schema.sql
var baselineSQL string

// steps bring a database up to date, in order. Its PRAGMA user_version
// counts the ones it has had, so a new database starts at the first and an
// older one at the first it lacks. A step never changes once released, and
// the release before must still run on what it leaves: people go back.
var steps = []step{
	{"the tables as of v1.2.2", baseline},
	{"schedules", schedules},
}

type step struct {
	what string
	run  func(ctx context.Context, tx *sql.Tx) error
}

// BackupName is the copy taken before an upgrade, beside the database.
// Each upgrade replaces the last one's.
const BackupName = "autothrottle-before-upgrade.db"

// upgrade runs the steps the database hasn't had, all or none of them: one
// that fails, or leaves the database unsound, leaves it as it was. One with
// anything in it is copied first.
func (d *DB) upgrade(ctx context.Context, path string, steps []step) (err error) {
	// One connection throughout: foreign_keys is a per-connection setting,
	// and can't change inside a transaction.
	conn, err := d.conn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer func() { _ = conn.Close() }()

	var from, tables int
	if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&from); err != nil {
		return fmt.Errorf("reading the database's version: %w", err)
	}
	if from == len(steps) {
		return nil
	}
	if from > len(steps) {
		slog.Warn("the database was last used by a newer version of AutoThrottle", "version", from, "expected", len(steps))
		return nil
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table'`).Scan(&tables); err != nil {
		return fmt.Errorf("reading the database: %w", err)
	}
	if tables > 0 {
		// The upgrade is undone if it fails, so a copy that can't be made
		// (a full disk, say) isn't worth not starting over.
		if backup, err := backUp(ctx, conn, path); err != nil {
			slog.Warn("couldn't copy the database before upgrading it", "error", err)
		} else {
			slog.Info("copied the database before upgrading it", "to", backup)
		}
	}

	// Damage from before isn't the upgrade's doing, and AutoThrottle ran with
	// it until now: refusing would only keep it from starting.
	before, err := unsound(ctx, conn)
	if err != nil {
		return fmt.Errorf("checking the database: %w", err)
	}
	if before != "" {
		slog.Warn("the database was already damaged before upgrading it", "problem", before)
	}
	// Off, so rebuilding a table cascades nothing. Checked before the commit.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("upgrading the database: %w", err)
	}
	defer func() {
		if _, onErr := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); onErr != nil && err == nil {
			err = fmt.Errorf("upgrading the database: %w", onErr)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("upgrading the database: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for i, s := range steps[from:] {
		if err := s.run(ctx, tx); err != nil {
			return fmt.Errorf("upgrading the database, step %d (%s): %w", from+i+1, s.what, err)
		}
	}
	after, err := unsound(ctx, tx)
	if err != nil {
		return fmt.Errorf("checking the upgraded database: %w", err)
	}
	if after != "" && before == "" {
		return fmt.Errorf("upgrading the database left it damaged, so it was undone: %s", after)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, len(steps))); err != nil {
		return fmt.Errorf("upgrading the database: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("upgrading the database: %w", err)
	}
	if tables > 0 {
		slog.Info("upgraded the database", "from", from, "to", len(steps))
	}
	return nil
}

// unsound is the first thing wrong with the database, or "": SQLite's own
// check of its pages, indexes and constraints, then rows that refer to
// ones that aren't there.
func unsound(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (string, error) {
	var found string
	if err := q.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&found); err != nil {
		return "", err
	}
	if found != "ok" {
		return found, nil
	}
	var orphans int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&orphans); err != nil {
		return "", err
	}
	if orphans > 0 {
		return fmt.Sprintf("%d rows lost what they refer to", orphans), nil
	}
	return "", nil
}

// backUp copies the database beside itself, complete before it takes the
// last copy's place. VACUUM INTO reads through the write-ahead log, which
// copying the file alone would miss.
func backUp(ctx context.Context, conn *sql.Conn, path string) (string, error) {
	backup := filepath.Join(filepath.Dir(path), BackupName)
	partial := backup + ".partial"
	if err := os.Remove(partial); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// Made first, for the owner only: SQLite would leave it readable to
	// everyone, and it holds the same secrets as the database.
	f, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, partial); err != nil {
		_ = os.Remove(partial)
		return "", err
	}
	if err := os.Rename(partial, backup); err != nil {
		_ = os.Remove(partial)
		return "", err
	}
	return backup, nil
}

// baseline makes a new database's tables, and brings one from any release
// up to v1.2.2 to the same: those kept no version, so it looks at what is
// there.
func baseline(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, baselineSQL); err != nil {
		return err
	}
	for _, c := range []struct{ table, column, definition string }{
		{"session_history", "title", "TEXT NOT NULL DEFAULT ''"},
		{"session_history", "device", "TEXT NOT NULL DEFAULT ''"},
		{"media_servers", "skip_audio_playback", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(ctx, tx, c.table, c.column, c.definition); err != nil {
			return err
		}
	}
	// Sessions stored as the raw token, from before hashing.
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE length(token) <> 64`); err != nil {
		return err
	}
	// Deluge joined the download client types in v1.1.0.
	var stored string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'downloaders'`).Scan(&stored); err != nil {
		return err
	}
	if strings.Contains(stored, "'deluge'") {
		return nil
	}
	_, definition, _ := strings.Cut(baselineSQL, "CREATE TABLE IF NOT EXISTS downloaders (")
	definition, _, _ = strings.Cut(definition, ");")
	return rebuildTable(ctx, tx, "downloaders", definition)
}

// schedules adds a downloader's time windows, throttling through its
// alternative speed, and the window an event is about: by name, so the
// line outlives the window.
func schedules(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
		ALTER TABLE downloaders ADD COLUMN use_alt_speed INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE events ADD COLUMN window_name TEXT;
		-- Minutes after midnight, wall clock; an end before the start is the
		-- next day's. days is a bitmask, bit 0 Sunday. Rates in KB/s, 0 is
		-- unlimited. throttle is whether playback still throttles.
		CREATE TABLE schedule_windows (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			downloader_id INTEGER NOT NULL REFERENCES downloaders(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			days INTEGER NOT NULL CHECK (days BETWEEN 1 AND 127),
			start_minute INTEGER NOT NULL CHECK (start_minute BETWEEN 0 AND 1439),
			end_minute INTEGER NOT NULL CHECK (end_minute BETWEEN 0 AND 1439 AND end_minute <> start_minute),
			download_limit INTEGER NOT NULL DEFAULT 0,
			upload_limit INTEGER NOT NULL DEFAULT 0,
			throttle INTEGER NOT NULL DEFAULT 1
		);
		CREATE INDEX idx_schedule_windows_downloader ON schedule_windows(downloader_id);`)
	return err
}

// addColumn adds a column to a table that lacks it.
func addColumn(ctx context.Context, tx *sql.Tx, table, column, definition string) error {
	columns, err := columnsOf(ctx, tx, table)
	if err != nil {
		return err
	}
	for _, c := range columns {
		if c == column {
			return nil
		}
	}
	_, err = tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+column+" "+definition)
	return err
}

func columnsOf(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	return queryStrings(ctx, tx, `SELECT name FROM pragma_table_info(?)`, table)
}

func queryStrings(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// rebuildTable recreates a table with a new definition, keeping its rows
// and indexes: SQLite can't change a CHECK constraint in place. SQLite's
// own recipe: a new table, the rows copied over, the old one dropped and
// the new one renamed, with foreign keys off throughout (upgrade sees to
// it) so the drop cascades nothing. References to the table from others
// are by name, so they follow the rename.
func rebuildTable(ctx context.Context, tx *sql.Tx, table, definition string) error {
	columns, err := columnsOf(ctx, tx, table)
	if err != nil {
		return err
	}
	cols := strings.Join(columns, ", ")
	// Indexes go with the dropped table.
	indexes, err := queryStrings(ctx, tx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL`, table)
	if err != nil {
		return err
	}
	// AUTOINCREMENT never reuses an id, deleted rows' included; the copy
	// alone would forget the ones above the highest left.
	var seq sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = ?`, table).Scan(&seq); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, stmt := range append([]string{
		"CREATE TABLE " + table + "_new (" + definition + ")",
		"INSERT INTO " + table + "_new (" + cols + ") SELECT " + cols + " FROM " + table,
		"DROP TABLE " + table,
		"ALTER TABLE " + table + "_new RENAME TO " + table,
	}, indexes...) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("rebuilding %s: %w", table, err)
		}
	}
	if seq.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = max(seq, ?) WHERE name = ?`, seq.Int64, table); err != nil {
			return fmt.Errorf("rebuilding %s: %w", table, err)
		}
	}
	return nil
}
