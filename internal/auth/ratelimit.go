package auth

import (
	"net/http"
	"sync"
	"time"
)

// LoginLimiter counts failed sign-ins per visitor's address, with a
// ceiling across all of them as the backstop against guessing. Counting
// per address means one visitor's failures can't lock everyone out, and
// counting only failures means signing in never uses up the allowance.
type LoginLimiter struct {
	mu        sync.Mutex
	failures  map[string][]time.Time
	all       []time.Time
	perAddr   int
	overall   int
	window    time.Duration
	proxies   TrustedProxies
	timeNowFn func() time.Time
}

// NewLoginLimiter allows 5 failures a minute from one address and 50 from
// all of them. Behind a trusted proxy, the address is the visitor's.
func NewLoginLimiter(proxies TrustedProxies) *LoginLimiter {
	return newLoginLimiter(loginRateMax, loginRateMaxOverall, loginRateWindow, proxies)
}

func newLoginLimiter(perAddr, overall int, window time.Duration, proxies TrustedProxies) *LoginLimiter {
	return &LoginLimiter{
		failures: map[string][]time.Time{},
		perAddr:  perAddr, overall: overall, window: window,
		proxies:   proxies,
		timeNowFn: time.Now,
	}
}

// Allow reports whether r's visitor may try now.
func (l *LoginLimiter) Allow(r *http.Request) bool {
	addr := l.proxies.ClientAddr(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forget(l.timeNowFn())
	return len(l.failures[addr]) < l.perAddr && len(l.all) < l.overall
}

// Failed records a failed attempt by r's visitor.
func (l *LoginLimiter) Failed(r *http.Request) {
	addr := l.proxies.ClientAddr(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.timeNowFn()
	l.forget(now)
	l.failures[addr] = append(l.failures[addr], now)
	l.all = append(l.all, now)
}

// forget drops failures older than the window. Failures are only recorded
// after Allow, so the overall ceiling also bounds how many addresses are
// kept.
func (l *LoginLimiter) forget(now time.Time) {
	cutoff := now.Add(-l.window)
	l.all = recent(l.all, cutoff)
	for addr, times := range l.failures {
		if times = recent(times, cutoff); len(times) == 0 {
			delete(l.failures, addr)
		} else {
			l.failures[addr] = times
		}
	}
}

func recent(times []time.Time, cutoff time.Time) []time.Time {
	live := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			live = append(live, t)
		}
	}
	return live
}
