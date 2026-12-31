package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/credential"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/live"
	"github.com/JaiMistry/autothrottle/internal/schedule"
)

// How long the clock sleeps at most, and how often a downloader with time
// windows is asked whether its own scheduler is on. Variables so tests can
// shorten them.
var (
	clockCheck     = time.Minute
	schedulerCheck = time.Minute
)

// RunClock re-resolves when a time window starts or ends, and turns
// throttling back on at the time set for it, until ctx ends. It sleeps until the next one does, and wakes at least once a minute, so
// a changed system clock is soon noticed.
func (s *Scheduler) RunClock(ctx context.Context) {
	day := s.now().YearDay()
	for {
		now := s.now()
		if today := now.YearDay(); today != day {
			day = today
			if !s.PausedUntil().IsZero() {
				live.Notify(s.notify, live.Dashboard) // its "tomorrow" is today now
			}
		}
		wait := clockCheck
		if next, ok := s.nextChange(now); ok {
			wait = min(wait, next.Sub(now))
		}
		// A little after it, so the minute has turned.
		t := time.NewTimer(max(wait, 0) + 50*time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.wake:
			t.Stop()
		case <-t.C:
		}
		if s.resumeIfDue(s.now()) || s.windowsMoved(s.now()) {
			s.resolveNow()
		}
	}
}

// resumeIfDue turns throttling back on once the time set for it has come,
// and reports whether it did.
func (s *Scheduler) resumeIfDue(now time.Time) bool {
	return s.setPaused(false, "throttling turned back on, at the time set for it", func() bool {
		return s.paused && !s.pausedUntil.IsZero() && !now.Before(s.pausedUntil)
	})
}

// nextChange is the soonest any enabled downloader's window starts or
// ends, or throttling turns itself back on.
func (s *Scheduler) nextChange(now time.Time) (next time.Time, ok bool) {
	if until := s.PausedUntil(); !until.IsZero() {
		next, ok = until, true
	}
	for _, w := range s.windowed() {
		if at, found := schedule.NextChange(w.windows, now); found && (!ok || at.Before(next)) {
			next, ok = at, true
		}
	}
	return next, ok
}

// windowsMoved reports a downloader in other hours than it was last
// applied in.
func (s *Scheduler) windowsMoved(now time.Time) bool {
	all := s.windowed()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exiting || s.paused {
		return false
	}
	for _, w := range all {
		applied, known := s.applied[w.downloader.ID]
		if !known || applied.failure != "" {
			continue // resolve and the retry loop see to these
		}
		if o, ok := schedule.Active(w.windows, now); ok != applied.scheduled || ok && !o.From.Equal(applied.window.From) {
			return true
		}
	}
	return false
}

type windowedDownloader struct {
	downloader db.Downloader
	windows    []schedule.Window
}

// windowed is every enabled downloader that has time windows.
func (s *Scheduler) windowed() []windowedDownloader {
	windows, err := s.db.ListWindows()
	if err != nil {
		slog.Error("scheduler: listing time windows", "error", err)
		return nil
	}
	if len(windows) == 0 {
		return nil
	}
	downloaders, err := s.db.ListDownloaders()
	if err != nil {
		slog.Error("scheduler: listing downloaders", "error", err)
		return nil
	}
	var out []windowedDownloader
	for _, dl := range downloaders {
		if dl.Enabled && len(windows[dl.ID]) > 0 {
			out = append(out, windowedDownloader{dl, windows[dl.ID]})
		}
	}
	return out
}

// WatchSchedulers asks every downloader that has time windows whether its
// own scheduler is on, at once and every minute after, until ctx ends.
func (s *Scheduler) WatchSchedulers(ctx context.Context) {
	t := time.NewTicker(schedulerCheck)
	defer t.Stop()
	for {
		s.checkSchedulers(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Scheduler) checkSchedulers(ctx context.Context) {
	changed := false
	for _, w := range s.windowed() {
		callCtx, cancel := context.WithTimeout(ctx, applyTimeout)
		on, err := s.SchedulerOn(callCtx, w.downloader)
		cancel()
		if err != nil {
			// Unreachable is the apply path's to report.
			slog.Debug("scheduler: checking a downloader's own scheduler", "downloader_id", w.downloader.ID, "error", clients.Redact(err))
			continue
		}
		changed = s.setConflict(w.downloader, on) || changed
	}
	if changed {
		s.ResolveAsync()
	}
}

// setConflict records whether a downloader's own scheduler is on, and
// reports whether that is news. It is logged once, when it starts.
func (s *Scheduler) setConflict(dl db.Downloader, on bool) bool {
	s.mu.Lock()
	changed := s.conflict[dl.ID] != on
	if on {
		s.conflict[dl.ID] = true
	} else {
		delete(s.conflict, dl.ID)
	}
	s.mu.Unlock()
	if !changed {
		return false
	}
	if on {
		s.event(db.Event{
			Level: "warn",
			Message: fmt.Sprintf("%s's own scheduler is on (“%s”), so its schedule here isn't being applied",
				dl.Name, clients.SchedulerCopyFor(dl.Type).Feature),
			DownloaderID: sql.NullInt64{Int64: dl.ID, Valid: true},
		})
	}
	live.Notify(s.notify, live.Dashboard)
	return true
}

var errNoSwitch = errors.New("AutoThrottle can't see this client's own scheduler")

// SchedulerOn asks a download client, saved or not, whether its own speed
// scheduler is on.
func (s *Scheduler) SchedulerOn(ctx context.Context, dl db.Downloader) (bool, error) {
	sw := s.switchFor(dl.Type)
	if sw == nil {
		return false, errNoSwitch
	}
	username, password, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil {
		return false, fmt.Errorf("reading credential: %w", err)
	}
	return sw.SchedulerOn(ctx, dl.URL, username, password)
}

// CheckScheduler is SchedulerOn for the edit panel: what it finds in a
// saved downloader counts at once, so the Dashboard agrees with the panel.
func (s *Scheduler) CheckScheduler(ctx context.Context, dl db.Downloader) (bool, error) {
	on, err := s.SchedulerOn(ctx, dl)
	if err != nil {
		return false, err
	}
	if s.hasWindows(dl) && s.setConflict(dl, on) {
		s.ResolveAsync()
	}
	return on, nil
}

// TurnOffScheduler turns off a download client's own speed scheduler, for
// "Turn it off for me", and makes sure it is off. AutoThrottle's limits
// are sent again after it: the schedule may have left its own.
func (s *Scheduler) TurnOffScheduler(ctx context.Context, dl db.Downloader) error {
	sw := s.switchFor(dl.Type)
	if sw == nil {
		return errNoSwitch
	}
	username, password, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil {
		return fmt.Errorf("reading credential: %w", err)
	}
	if err := sw.TurnOffScheduler(ctx, dl.URL, username, password); err != nil {
		return err
	}
	on, err := sw.SchedulerOn(ctx, dl.URL, username, password)
	if err != nil {
		return err
	}
	if on {
		return errors.New("it was still on afterwards")
	}
	saved := s.isSaved(dl)
	s.event(db.Event{
		Level:        "info",
		Message:      clients.SchedulerCopyFor(dl.Type).Log,
		DownloaderID: sql.NullInt64{Int64: dl.ID, Valid: saved},
	})
	if !saved {
		return nil
	}
	s.setConflict(dl, false)
	s.mu.Lock()
	if state, ok := s.applied[dl.ID]; ok {
		state.stale = true
		s.applied[dl.ID] = state
	}
	s.mu.Unlock()
	s.ResolveAsync()
	return nil
}

// isSaved reports whether dl reaches its client as the stored one does.
// The edit panel may be trying out other details.
func (s *Scheduler) isSaved(dl db.Downloader) bool {
	if dl.ID == 0 {
		return false
	}
	stored, err := s.db.GetDownloader(dl.ID)
	return err == nil && sameConnection(stored, dl)
}

func (s *Scheduler) hasWindows(dl db.Downloader) bool {
	if !s.isSaved(dl) {
		return false
	}
	windows, err := s.db.DownloaderWindows(dl.ID)
	return err == nil && len(windows) > 0
}
