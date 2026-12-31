package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
)

// throttledDownloader leaves a downloader throttled by a playing session.
func throttledDownloader(t *testing.T) (*Scheduler, *db.DB, *fakeLimiter, int64) {
	t.Helper()
	s, database, limiter := newTestScheduler(t)
	msID, dlID := addServerAndDownloader(t, database)
	if _, err := database.CreateMapping(msID, dlID); err != nil {
		t.Fatal(err)
	}
	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, true)
	s.resolve(context.Background())
	if !s.State(dlID).Throttled {
		t.Fatal("the downloader isn't throttled to begin with")
	}
	return s, database, limiter, dlID
}

func lastEvent(t *testing.T, database *db.DB) db.Event {
	t.Helper()
	events, err := database.ListEvents(1)
	if err != nil || len(events) != 1 {
		t.Fatalf("events %+v, err %v", events, err)
	}
	return events[0]
}

// Turning a throttled downloader off puts its default rates back, once.
func TestTurningOffAThrottledDownloaderRestoresIt(t *testing.T) {
	s, database, limiter, dlID := throttledDownloader(t)
	dl, _ := database.GetDownloader(dlID)
	dl.Enabled = false
	if _, err := database.SaveDownloader(dl, nil); err != nil {
		t.Fatal(err)
	}
	s.resolve(context.Background())

	got := limiter.snapshot()
	if last := got[len(got)-1]; last.download != 0 || last.upld != 0 || last.url != dl.URL {
		t.Errorf("last call %+v, want the default rates sent to %s", last, dl.URL)
	}
	if e := lastEvent(t, database); e.Message != "restored default rate for qbit (it was turned off)" || e.DownloaderID.Int64 != dlID {
		t.Errorf("event %+v", e)
	}
	if s.State(dlID).Known {
		t.Error("a downloader turned off is still tracked")
	}

	before := len(limiter.snapshot())
	s.resolve(context.Background())
	if len(limiter.snapshot()) != before {
		t.Error("a downloader turned off was sent rates again")
	}
}

// Deleting a throttled downloader restores it too, at the address and
// with the login it had.
func TestDeletingAThrottledDownloaderRestoresIt(t *testing.T) {
	s, database, limiter, dlID := throttledDownloader(t)
	dl, _ := database.GetDownloader(dlID)
	if err := database.DeleteDownloader(dlID); err != nil {
		t.Fatal(err)
	}
	s.resolve(context.Background())

	got := limiter.snapshot()
	if last := got[len(got)-1]; last.download != 0 || last.upld != 0 || last.url != dl.URL {
		t.Errorf("last call %+v, want the default rates sent to %s", last, dl.URL)
	}
	// The event can't point at a downloader that no longer exists.
	if e := lastEvent(t, database); e.Message != "restored default rate for qbit (it was removed)" || e.DownloaderID.Valid {
		t.Errorf("event %+v", e)
	}
}

// A restore that fails is reported once and not retried: the downloader
// is no longer AutoThrottle's to manage.
func TestAFailedRestoreIsReportedOnce(t *testing.T) {
	s, database, _, dlID := throttledDownloader(t)
	s.limiterFor = func(string) clients.RateLimiter { return failingLimiter{} }
	dl, _ := database.GetDownloader(dlID)
	dl.Enabled = false
	if _, err := database.SaveDownloader(dl, nil); err != nil {
		t.Fatal(err)
	}
	s.resolve(context.Background())
	e := lastEvent(t, database)
	if e.Level != "warn" || !strings.HasPrefix(e.Message, "couldn't restore the default rate for qbit after it was turned off") {
		t.Errorf("event %+v", e)
	}
	s.resolve(context.Background())
	if again := lastEvent(t, database); again.ID != e.ID {
		t.Errorf("reported again: %+v", again)
	}
}

type failingLimiter struct{}

func (failingLimiter) SetLimits(context.Context, string, string, string, int64, int64) error {
	return errors.New("connection refused")
}
