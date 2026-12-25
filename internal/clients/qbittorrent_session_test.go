package clients

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// qbitStub is a qBittorrent that counts sign-ins, accepts one password,
// and can forget its sessions the way a restart does. It refuses a wrong
// password the way 5.x does (401), or the way 4.x does (200 "Fails.") with
// v4 set.
type qbitStub struct {
	mu       sync.Mutex
	v4       bool
	password string
	sid      string
	logins   int
	limits   int
}

func newQbitStub(t *testing.T, password string) (*qbitStub, *httptest.Server) {
	stub := &qbitStub{password: password, sid: "one"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		if r.URL.Path == "/api/v2/auth/login" {
			stub.logins++
			if r.FormValue("password") != stub.password {
				if stub.v4 {
					_, _ = w.Write([]byte("Fails."))
				} else {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
				}
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: stub.sid, Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if c, err := r.Cookie("SID"); err != nil || c.Value != stub.sid {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		stub.limits++
	}))
	t.Cleanup(srv.Close)
	return stub, srv
}

func (s *qbitStub) counts() (logins, limits int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logins, s.limits
}

func TestQBittorrentAppliesReuseOneSession(t *testing.T) {
	stub, srv := newQbitStub(t, "right")
	for range 3 {
		if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "right", 500, 100); err != nil {
			t.Fatal(err)
		}
	}
	if logins, limits := stub.counts(); logins != 1 || limits != 3 {
		t.Errorf("3 applies: %d sign-ins and %d writes, want 1 and 3", logins, limits)
	}
}

// After a restart or an expired session qBittorrent answers 403: sign in
// again, once, and carry on.
func TestQBittorrentSignsInAgainWhenItsSessionEnds(t *testing.T) {
	stub, srv := newQbitStub(t, "right")
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "right", 500, 100); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	stub.sid = "two"
	stub.mu.Unlock()
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "right", 500, 100); err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	if logins, limits := stub.counts(); logins != 2 || limits != 2 {
		t.Errorf("%d sign-ins and %d writes, want 2 and 2", logins, limits)
	}
}

// A rejected password is sent once, however often the apply is retried,
// so qBittorrent never bans AutoThrottle's address over it.
func TestQBittorrentDoesNotResendARejectedPassword(t *testing.T) {
	for _, v4 := range []bool{false, true} {
		name := map[bool]string{false: "qBittorrent 5", true: "qBittorrent 4"}[v4]
		t.Run(name, func(t *testing.T) { testRejectedPasswordNotResent(t, v4) })
	}
}

func testRejectedPasswordNotResent(t *testing.T, v4 bool) {
	stub, srv := newQbitStub(t, "right")
	stub.v4 = v4
	var first error
	for i := range 10 {
		err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "wrong", 500, 100)
		if !errors.Is(err, errQBittorrentLoginRejected) || !strings.Contains(err.Error(), "won't be tried again") {
			t.Fatalf("apply %d: %v", i, err)
		}
		if first == nil {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("the failure changed wording (it's logged once per wording): %q then %q", first, err)
		}
	}
	if logins, _ := stub.counts(); logins != 1 {
		t.Fatalf("10 applies with a rejected password signed in %d times, want 1", logins)
	}

	// A new password is a new sign-in.
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "right", 500, 100); err != nil {
		t.Fatalf("with the right password: %v", err)
	}
	if logins, _ := stub.counts(); logins != 2 {
		t.Errorf("the new password signed in %d times in all, want 2", logins)
	}
}

// Fixed on qBittorrent's side instead: a passing connection test with the
// same password lets applies use it again.
func TestQBittorrentPassingTestClearsARejection(t *testing.T) {
	stub, srv := newQbitStub(t, "right")
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "old", 500, 100); !errors.Is(err, errQBittorrentLoginRejected) {
		t.Fatalf("want a rejection, got %v", err)
	}
	stub.mu.Lock()
	stub.password = "old"
	stub.mu.Unlock()

	// Applies alone still don't try it.
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "old", 500, 100); !errors.Is(err, errQBittorrentLoginRejected) {
		t.Fatalf("before the test: %v", err)
	}
	if err := TestQBittorrent(context.Background(), srv.URL, "u", "old"); err != nil {
		t.Fatalf("connection test: %v", err)
	}
	if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "old", 500, 100); err != nil {
		t.Fatalf("after a passing test: %v", err)
	}
	// The test's session is the one applies use.
	if logins, _ := stub.counts(); logins != 2 {
		t.Errorf("%d sign-ins, want 2 (the rejected one and the test)", logins)
	}
}

// The minute read-back shares the applies' session, and their patience: a
// rejected password isn't sent again by it either.
func TestQBittorrentReadBackDoesNotResendARejectedPassword(t *testing.T) {
	stub, srv := newQbitStub(t, "right")
	for range 10 {
		if _, err := (QBittorrent{}).Inspect(context.Background(), srv.URL, "u", "wrong"); !errors.Is(err, errQBittorrentLoginRejected) {
			t.Fatalf("read-back: %v", err)
		}
		if err := SetQBittorrentLimits(context.Background(), srv.URL, "u", "wrong", 500, 100); !errors.Is(err, errQBittorrentLoginRejected) {
			t.Fatalf("apply: %v", err)
		}
	}
	if logins, _ := stub.counts(); logins != 1 {
		t.Errorf("signed in %d times, want 1", logins)
	}
}
