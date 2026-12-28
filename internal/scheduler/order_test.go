package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/live"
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

// slowLimiter holds every call to one client until released.
type slowLimiter struct {
	fakeLimiter
	slow    string
	release chan struct{}
}

func (l *slowLimiter) SetLimits(ctx context.Context, baseURL, user, pass string, down, up int64) error {
	if baseURL == l.slow {
		select {
		case <-l.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return l.fakeLimiter.SetLimits(ctx, baseURL, user, pass, down, up)
}

// The throttle period, and so the Dashboard's timer, starts with the
// first client throttled, not once a slow one has answered.
func TestThrottlePeriodStartsBeforeASlowClientAnswers(t *testing.T) {
	s, database, _ := newTestScheduler(t)
	msID, dlID := addServerAndDownloader(t, database)
	slowID, err := database.SaveDownloader(db.Downloader{
		Name: "transmission", Type: "transmission", URL: "http://transmission.invalid",
		BackupDownloadLimit: 500, BackupUploadLimit: 100, Enabled: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{dlID, slowID} {
		if _, err := database.CreateMapping(msID, id); err != nil {
			t.Fatal(err)
		}
	}
	limiter := &slowLimiter{slow: "http://transmission.invalid", release: make(chan struct{})}
	s.limiterFor = func(string) clients.RateLimiter { return limiter }
	defer close(limiter.release)
	heard := &inOrder{}
	s.SetNotifier(heard)

	s.HandleSessionEvent(msID, clients.Session{Key: "a"}, true)
	waitForCalls(t, &limiter.fakeLimiter, 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := s.ThrottlingSince(); ok {
			// And the open page hears of it then: the slow client is still
			// held, so this can't be the notice that ends the resolve.
			eventually(t, "the Dashboard to hear the timer start", heard.dashboardAfterHistory)
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no throttle period while one client was throttled and another still answering")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// inOrder records the topics announced, in order.
type inOrder struct {
	mu     sync.Mutex
	topics []live.Topic
}

func (n *inOrder) Notify(t live.Topic) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.topics = append(n.topics, t)
}

// dashboardAfterHistory reports a Dashboard notice after a History one,
// which a throttle period opening sends.
func (n *inOrder) dashboardAfterHistory() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	opened := false
	for _, t := range n.topics {
		switch {
		case t == live.History:
			opened = true
		case t == live.Dashboard && opened:
			return true
		}
	}
	return false
}
