package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
)

// gatedLimiter holds its first call until released, and records each call
// as it completes: the order the client would end up seeing them.
type gatedLimiter struct {
	fakeLimiter
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newGatedLimiter() *gatedLimiter {
	return &gatedLimiter{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedLimiter) SetLimits(ctx context.Context, baseURL, user, pass string, down, up int64) error {
	first := false
	g.once.Do(func() { first = true })
	if first {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.fakeLimiter.SetLimits(ctx, baseURL, user, pass, down, up)
}

func waitForCalls(t *testing.T, f *fakeLimiter, n int) []call {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := f.snapshot()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited for %d calls, got %+v", n, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Playback that stops while the throttle is still being applied ends at
// the default rates: the later decision is the one the client keeps.
func TestALaterDecisionLandsLast(t *testing.T) {
	s, database, _ := newTestScheduler(t)
	msID, dlID := addServerAndDownloader(t, database)
	if _, err := database.CreateMapping(msID, dlID); err != nil {
		t.Fatal(err)
	}
	gated := newGatedLimiter()
	s.limiterFor = func(string) clients.RateLimiter { return gated }

	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, true)
	<-gated.entered // the throttle is on its way to the client
	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, false)
	time.Sleep(50 * time.Millisecond) // room for an overlapping resolve to run
	close(gated.release)

	got := waitForCalls(t, &gated.fakeLimiter, 2)
	if last := got[len(got)-1]; last.download != 0 || last.upld != 0 {
		t.Errorf("the client was left at %d/%d, want the default rates; calls %+v", last.download, last.upld, got)
	}
	if st := s.State(dlID); st.Throttled {
		t.Error("the downloader still reads throttled")
	}
}

// A burst of events while one resolve runs is covered by a single
// resolve after it, not one each.
func TestABurstWhileResolvingQueuesOneResolve(t *testing.T) {
	s, database, _ := newTestScheduler(t)
	msID, dlID := addServerAndDownloader(t, database)
	if _, err := database.CreateMapping(msID, dlID); err != nil {
		t.Fatal(err)
	}
	gated := newGatedLimiter()
	s.limiterFor = func(string) clients.RateLimiter { return gated }

	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, true)
	<-gated.entered
	for _, active := range []bool{false, true, false, true, false} {
		s.HandleSessionEvent(msID, clients.Session{Key: "a"}, active)
	}
	close(gated.release)

	waitForCalls(t, &gated.fakeLimiter, 2)
	time.Sleep(100 * time.Millisecond) // anything else queued would land by now
	if got := gated.snapshot(); len(got) != 2 {
		t.Errorf("calls %+v, want the throttle and then one restore", got)
	}
}

// Release, for an exit, doesn't wait behind an apply that hangs: it
// cancels it and restores within its own deadline.
func TestReleaseCancelsAHangingApply(t *testing.T) {
	s, database, _ := newTestScheduler(t)
	msID, dlID := addServerAndDownloader(t, database)
	if _, err := database.CreateMapping(msID, dlID); err != nil {
		t.Fatal(err)
	}
	gated := newGatedLimiter() // never released: the first call hangs
	s.limiterFor = func(string) clients.RateLimiter { return gated }

	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, true)
	<-gated.entered

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	s.Release(ctx)
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("Release took %s behind the hanging apply", waited)
	}
	got := gated.snapshot()
	if len(got) == 0 || got[len(got)-1].download != 0 || got[len(got)-1].upld != 0 {
		t.Errorf("calls %+v, want the default rates last", got)
	}
}
