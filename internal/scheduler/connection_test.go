package scheduler

import (
	"context"
	"database/sql"
	"testing"

	"github.com/JaiMistry/autothrottle/internal/credential"
	"github.com/JaiMistry/autothrottle/internal/db"
)

// A throttled downloader moved to another address, or given another
// login, gets its rates there at once; one only renamed doesn't.
func TestAConnectionChangeReappliesTheRates(t *testing.T) {
	s, database, limiter, dlID := throttledDownloader(t)
	key := make([]byte, 32) // newTestScheduler's key
	login, err := credential.Encrypt(key, "admin", "new-password")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		change func(dl *db.Downloader)
		url    string
	}{
		{"a new address", func(dl *db.Downloader) { dl.URL = "http://qbit-moved.invalid" }, "http://qbit-moved.invalid"},
		{"a new login", func(dl *db.Downloader) { dl.CredentialEncrypted = sql.NullString{String: login, Valid: true} }, "http://qbit-moved.invalid"},
	}
	for _, c := range cases {
		dl, _ := database.GetDownloader(dlID)
		c.change(&dl)
		if _, err := database.SaveDownloader(dl, nil); err != nil {
			t.Fatal(err)
		}
		before := len(limiter.snapshot())
		s.resolve(context.Background())
		got := limiter.snapshot()
		if len(got) != before+1 {
			t.Fatalf("%s: calls %+v, want one more", c.name, got[before:])
		}
		if last := got[len(got)-1]; last.url != c.url || last.download != 500 || last.upld != 100 {
			t.Errorf("%s: last call %+v, want the throttled rates at %s", c.name, last, c.url)
		}
		if e := lastEvent(t, database); e.Message != "reapplied rate limits to qbit (its connection settings changed)" {
			t.Errorf("%s: event %q", c.name, e.Message)
		}
	}

	dl, _ := database.GetDownloader(dlID)
	dl.Name = "qBittorrent"
	if _, err := database.SaveDownloader(dl, nil); err != nil {
		t.Fatal(err)
	}
	before := len(limiter.snapshot())
	s.resolve(context.Background())
	if got := limiter.snapshot(); len(got) != before {
		t.Errorf("a rename sent rates again: %+v", got[before:])
	}
}
