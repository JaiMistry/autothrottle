// Package db is the SQLite data layer.
package db

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// DB wraps a SQLite connection with the app's data access methods.
type DB struct {
	conn *sql.DB
	// onEvents runs after the event log changes, so an open Logs page
	// can show it. Set once, before anything writes.
	onEvents func()
}

// OnEventsChanged registers fn to run whenever an event is written or
// the log is cleared.
func (d *DB) OnEventsChanged(fn func()) { d.onEvents = fn }

func (d *DB) eventsChanged() {
	if d.onEvents != nil {
		d.onEvents()
	}
}

// Open opens (creating if needed) the SQLite database at path and brings
// it up to date.
func Open(path string) (*DB, error) {
	conn, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	// One connection: SQLite has one writer, and this avoids SQLITE_BUSY.
	conn.SetMaxOpenConns(1)

	database := &DB{conn: conn}
	if err := database.upgrade(context.Background(), path, steps); err != nil {
		_ = conn.Close() // already returning the more relevant error
		return nil, err
	}
	return database, nil
}

// Close closes the underlying connection.
func (d *DB) Close() error {
	return d.conn.Close()
}
