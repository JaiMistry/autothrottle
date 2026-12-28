package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/JaiMistry/autothrottle/internal/schedule"
)

var (
	nightWindow = schedule.Window{Name: "Night window", Days: schedule.EveryDay, End: 7 * 60}
	workWindow  = schedule.Window{Name: "Work hours", Days: schedule.Weekdays, Start: 9 * 60, End: 17 * 60, DownloadKBps: 4000, UploadKBps: 800, Throttle: true}
)

func TestSaveDownloaderStoresItsWindowsWithIt(t *testing.T) {
	d := newTestDB(t)
	id, err := d.SaveDownloader(Downloader{Name: "qBittorrent", Type: "qbittorrent", URL: "http://qb", AlternativeSpeed: true, Enabled: true},
		[]schedule.Window{workWindow, nightWindow})
	if err != nil {
		t.Fatal(err)
	}
	other := addTestDownloader(t, d, "Transmission")

	got, err := d.DownloaderWindows(id)
	if err != nil || !reflect.DeepEqual(got, []schedule.Window{workWindow, nightWindow}) {
		t.Fatalf("windows = %+v, %v", got, err)
	}
	dl, err := d.GetDownloader(id)
	if err != nil || !dl.AlternativeSpeed {
		t.Fatalf("downloader = %+v, %v", dl, err)
	}

	// Saving replaces the lot; another downloader's are its own.
	dl.Name, dl.AlternativeSpeed = "Renamed", false
	if _, err := d.SaveDownloader(dl, []schedule.Window{nightWindow}); err != nil {
		t.Fatal(err)
	}
	all, err := d.ListWindows()
	if err != nil || len(all[id]) != 1 || len(all[other]) != 0 {
		t.Fatalf("all = %+v, %v", all, err)
	}

	// One that can't be stored leaves everything as it was.
	dl.Name = "Half saved"
	bad := nightWindow
	bad.Days = 0
	if _, err := d.SaveDownloader(dl, []schedule.Window{workWindow, bad}); err == nil {
		t.Fatal("stored a window with no days")
	}
	dl, _ = d.GetDownloader(id)
	if got, _ := d.DownloaderWindows(id); dl.Name != "Renamed" || dl.AlternativeSpeed || len(got) != 1 {
		t.Errorf("half saved: %+v with %+v", dl, got)
	}

	if err := d.DeleteDownloader(id); err != nil {
		t.Fatal(err)
	}
	if all, _ := d.ListWindows(); len(all) != 0 {
		t.Errorf("windows outlived their downloader: %+v", all)
	}
}

func TestWindowsRejectWhatTheScheduleCannotHold(t *testing.T) {
	d := newTestDB(t)
	dl := Downloader{Name: "q", Type: "qbittorrent", URL: "http://q", Enabled: true}
	for name, w := range map[string]schedule.Window{
		"no days":            {Name: "w", End: 60},
		"early time":         {Name: "w", Days: 1, Start: -1, End: 60},
		"late time":          {Name: "w", Days: 1, End: 1440},
		"same start and end": {Name: "w", Days: 1, Start: 60, End: 60},
	} {
		if _, err := d.SaveDownloader(dl, []schedule.Window{w}); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
}

// A database from v1.2.2 gains schedules switched off: its downloaders
// keep everything, use no alternative speed and have no windows.
func TestSchedulesUpgradeChangesNothingSetUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	conn, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	d := &DB{conn: conn}
	conn.SetMaxOpenConns(1)
	if err := d.upgrade(context.Background(), path, steps[:1]); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO downloaders (id, name, type, url, credential_encrypted, default_download_limit, backup_upload_limit)
		 VALUES (1, 'Deluge', 'deluge', 'http://deluge', 'secret', 9000, 200)`,
		`INSERT INTO events (level, message, downloader_id) VALUES ('info', 'throttled Deluge', 1)`,
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close()

	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	dl, err := d.GetDownloader(1)
	if err != nil || dl.Name != "Deluge" || dl.CredentialEncrypted.String != "secret" || dl.DefaultDownloadLimit != 9000 || dl.BackupUploadLimit != 200 || dl.AlternativeSpeed || !dl.Enabled {
		t.Fatalf("downloader after the upgrade = %+v, %v", dl, err)
	}
	if windows, err := d.ListWindows(); err != nil || len(windows) != 0 {
		t.Fatalf("windows = %+v, %v", windows, err)
	}
	events, err := d.ListEvents(5)
	if err != nil || len(events) != 1 || events[0].WindowName.Valid {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

// An event keeps its window's name after the window is gone.
func TestEventsNameTheirWindow(t *testing.T) {
	d := newTestDB(t)
	if err := d.InsertEvent(Event{Level: "info", Message: "Night window started", WindowName: sql.NullString{String: "Night window", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertEvent(Event{Level: "info", Message: "dated", OccurredAt: "2026-12-01T00:00:00.000Z", WindowName: sql.NullString{String: "Work hours", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	events, err := d.ListEvents(5)
	if err != nil || len(events) != 2 || events[0].WindowName.String != "Night window" || events[1].WindowName.String != "Work hours" {
		t.Errorf("events = %+v, %v", events, err)
	}
}
