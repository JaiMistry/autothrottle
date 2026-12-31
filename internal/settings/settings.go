// Package settings holds AutoThrottle's fixed internal timings, and the
// one thing a user switches from the UI: whether throttling is off.
package settings

import (
	"log/slog"
	"strconv"
	"time"

	"github.com/JaiMistry/autothrottle/internal/db"
)

const (
	// SessionReconcileInterval is how often each media server's session
	// list is re-read to correct anything the live feed missed.
	SessionReconcileInterval = 60 * time.Second

	// HeartbeatInterval is how often a running process records it is
	// alive, which bounds how precisely history knows when it stopped.
	HeartbeatInterval = time.Minute

	// EventRetention keeps the event log, session history and throttle
	// history.
	EventRetention = 90 * 24 * time.Hour

	// MaintenanceInterval is how often retention runs.
	MaintenanceInterval = time.Hour

	// RestoreDelay holds a throttle this long after a TV episode ends in
	// its closing stretch (EpisodeEnd) before restoring default rates, so
	// autoplay's next episode doesn't flip the downloaders off and back on.
	// Anything else restores at once, a show's last episode included.
	RestoreDelay = 30 * time.Second

	// EpisodeEnd is an episode's closing stretch, where the credits and
	// autoplay's countdown are: its last 5 minutes, or its last tenth if
	// that is longer. An episode stopped before it was left by choice.
	EpisodeEnd = 5 * time.Minute
)

// The pause switch, when it was last switched on, and when it switches
// itself off again.
const (
	keyPaused      = "throttle.paused"
	keyPausedSince = "throttle.paused_since"
	keyPausedUntil = "throttle.paused_until"
)

// Store persists the pause switch.
type Store struct {
	db *db.DB
}

func New(database *db.DB) *Store { return &Store{db: database} }

// Paused reports the pause-all override, persisted so a restart does
// not silently re-enable throttling.
func (s *Store) Paused() bool {
	raw, ok, err := s.db.GetSetting(keyPaused)
	if err != nil {
		slog.Error("settings: reading the pause switch", "error", err)
		return false
	}
	if !ok {
		return false
	}
	paused, err := strconv.ParseBool(raw)
	if err != nil {
		slog.Warn("settings: unreadable pause switch, treating as off", "value", raw)
		return false
	}
	return paused
}

func (s *Store) SetPaused(paused bool) error {
	// Switching off again while off keeps the original time, and its end.
	if paused && !s.Paused() {
		if err := s.SetPausedUntil(time.Time{}); err != nil {
			return err
		}
		if err := s.db.SetSetting(keyPausedSince, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return s.db.SetSetting(keyPaused, strconv.FormatBool(paused))
}

// PausedSince is when throttling was disabled; ok is false while it is
// not, or if the time was never recorded.
func (s *Store) PausedSince() (since time.Time, ok bool) {
	if !s.Paused() {
		return time.Time{}, false
	}
	raw, found, err := s.db.GetSetting(keyPausedSince)
	if err != nil || !found {
		return time.Time{}, false
	}
	since, err = time.Parse(time.RFC3339, raw)
	return since, err == nil
}

// SetPausedUntil keeps when throttling turns itself back on; the zero time
// is never.
func (s *Store) SetPausedUntil(until time.Time) error {
	value := ""
	if !until.IsZero() {
		value = until.UTC().Format(time.RFC3339)
	}
	return s.db.SetSetting(keyPausedUntil, value)
}

// PausedUntil is when throttling turns itself back on, the zero time if
// it doesn't.
func (s *Store) PausedUntil() time.Time {
	since, ok := s.PausedSince()
	if !ok {
		return time.Time{}
	}
	raw, _, err := s.db.GetSetting(keyPausedUntil)
	if err != nil {
		slog.Error("settings: reading when throttling turns back on", "error", err)
		return time.Time{}
	}
	// One from before it was last switched off was left by an earlier
	// release, which doesn't clear it.
	until, err := time.Parse(time.RFC3339, raw)
	if err != nil || !until.After(since) {
		return time.Time{}
	}
	return until
}
