package db

import (
	"fmt"

	"github.com/JaiMistry/autothrottle/internal/schedule"
)

const windowColumns = `name, days, start_minute, end_minute, download_limit, upload_limit, throttle`

// ListWindows returns every downloader's time windows, by downloader ID,
// each in the order they were added.
func (d *DB) ListWindows() (map[int64][]schedule.Window, error) {
	return d.windows(``)
}

// DownloaderWindows returns one downloader's time windows in the order
// they were added.
func (d *DB) DownloaderWindows(downloaderID int64) ([]schedule.Window, error) {
	all, err := d.windows(` WHERE downloader_id = ?`, downloaderID)
	return all[downloaderID], err
}

func (d *DB) windows(where string, args ...any) (map[int64][]schedule.Window, error) {
	rows, err := d.conn.Query(`SELECT downloader_id, `+windowColumns+` FROM schedule_windows`+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int64][]schedule.Window)
	for rows.Next() {
		var downloaderID int64
		var w schedule.Window
		if err := rows.Scan(&downloaderID, &w.Name, &w.Days, &w.Start, &w.End, &w.DownloadKBps, &w.UploadKBps, &w.Throttle); err != nil {
			return nil, err
		}
		out[downloaderID] = append(out[downloaderID], w)
	}
	return out, rows.Err()
}

// SaveDownloader stores a downloader, new when its ID is 0, together with
// all of its time windows: both or neither. It stores what it is given:
// checking the windows is the caller's job.
func (d *DB) SaveDownloader(dl Downloader, windows []schedule.Window) (int64, error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if dl.ID == 0 {
		dl.ID, err = createDownloader(tx, dl)
	} else {
		err = updateDownloader(tx, dl)
	}
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM schedule_windows WHERE downloader_id = ?`, dl.ID); err != nil {
		return 0, fmt.Errorf("replacing time windows: %w", err)
	}
	for _, w := range windows {
		if _, err := tx.Exec(
			`INSERT INTO schedule_windows (downloader_id, `+windowColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			dl.ID, w.Name, w.Days, w.Start, w.End, w.DownloadKBps, w.UploadKBps, w.Throttle,
		); err != nil {
			return 0, fmt.Errorf("saving time window %s: %w", w.Name, err)
		}
	}
	return dl.ID, tx.Commit()
}
