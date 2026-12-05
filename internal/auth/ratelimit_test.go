package auth

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func from(addr string, forwarded ...string) *http.Request {
	r := httptest.NewRequest("POST", "/login", nil)
	r.RemoteAddr = net.JoinHostPort(addr, "40000")
	for _, f := range forwarded {
		r.Header.Add("X-Forwarded-For", f)
	}
	return r
}

func TestLoginLimiterCountsFailuresPerAddress(t *testing.T) {
	now := time.Now()
	l := newLoginLimiter(3, 50, time.Minute, nil)
	l.timeNowFn = func() time.Time { return now }
	attacker, owner := from("203.0.113.9"), from("192.168.1.20")

	for i := range 3 {
		if !l.Allow(attacker) {
			t.Fatalf("failure %d was refused early", i+1)
		}
		l.Failed(attacker)
	}
	if l.Allow(attacker) {
		t.Fatal("a 4th try within the minute was allowed")
	}
	if !l.Allow(owner) {
		t.Fatal("another address was locked out by the first one's failures")
	}

	now = now.Add(time.Minute + time.Second)
	if !l.Allow(attacker) {
		t.Fatal("still refused after the minute passed")
	}
}

// Signing in never uses up the allowance: only failures count.
func TestLoginLimiterIgnoresSuccesses(t *testing.T) {
	l := newLoginLimiter(3, 50, time.Minute, nil)
	r := from("192.168.1.20")
	for i := range 10 {
		if !l.Allow(r) {
			t.Fatalf("attempt %d refused with no failures", i+1)
		}
	}
}

// Many addresses together still hit the overall ceiling.
func TestLoginLimiterOverallCeiling(t *testing.T) {
	l := newLoginLimiter(3, 10, time.Minute, nil)
	for i := range 10 {
		r := from("203.0.113." + string(rune('0'+i)))
		if !l.Allow(r) {
			t.Fatalf("address %d refused under the ceiling", i)
		}
		l.Failed(r)
	}
	if l.Allow(from("198.51.100.1")) {
		t.Fatal("a new address got in past the overall ceiling")
	}
	if len(l.failures) > 10 {
		t.Errorf("%d addresses kept, the ceiling should bound it", len(l.failures))
	}
}

func TestClientAddr(t *testing.T) {
	proxies, err := ParseTrustedProxies("172.18.0.0/16, 10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		r    *http.Request
		want string
	}{
		{"direct", from("192.168.1.20"), "192.168.1.20"},
		{"an untrusted peer's header is ignored", from("192.168.1.20", "1.2.3.4"), "192.168.1.20"},
		{"through a trusted proxy", from("172.18.0.2", "203.0.113.9"), "203.0.113.9"},
		{"a forged entry left of the real one is ignored", from("172.18.0.2", "6.6.6.6, 203.0.113.9"), "203.0.113.9"},
		{"through two trusted proxies", from("172.18.0.2", "203.0.113.9, 10.0.0.5"), "203.0.113.9"},
		{"headers on separate lines", from("172.18.0.2", "6.6.6.6", "203.0.113.9"), "203.0.113.9"},
		{"a trusted proxy with no header", from("172.18.0.2"), "172.18.0.2"},
		{"an unreadable entry stops the walk", from("172.18.0.2", "203.0.113.9, junk"), "172.18.0.2"},
		{"IPv4 written as IPv6", from("::ffff:172.18.0.2", "203.0.113.9"), "203.0.113.9"},
	}
	for _, c := range cases {
		if got := proxies.ClientAddr(c.r); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	// None set, as on every install until someone sets it: the header never counts.
	if got := TrustedProxies(nil).ClientAddr(from("172.18.0.2", "203.0.113.9")); got != "172.18.0.2" {
		t.Errorf("no trusted proxies: %s, want the peer", got)
	}
}

func TestParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies(" 172.18.0.0/16,192.168.1.5  fd00::/8 ")
	if err != nil || len(got) != 3 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := ParseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"traefik", "172.18.0.0/40", "192.168.1"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
