package clients

import (
	"context"
	"fmt"
)

// Downloader describes one type of download client: what the page and the
// scheduler need to know about it, apart from how its API is spoken.
type Downloader struct {
	Type  string // as stored
	Label string
	// Port is its web page's usual one, for the form's example address.
	Port string
	// PasswordOnly is a client that signs in without a username.
	PasswordOnly bool
	// RateNote explains rates the client itself shows differently.
	RateNote string
	// Limiter sets its speed limits. One that is also an AlternativeSpeeder
	// or a SchedulerSwitch gets those features too.
	Limiter   RateLimiter
	Test      func(ctx context.Context, baseURL, username, password string) error
	Scheduler SchedulerCopy
}

// AlternativeSpeed reports whether the client has a second set of limits.
func (d Downloader) AlternativeSpeed() bool {
	_, ok := d.Limiter.(AlternativeSpeeder)
	return ok
}

// Downloaders is every type of download client this build can control, in
// the order the form offers them. The first is a new one's default. The
// downloaders table lists the types it accepts too.
func Downloaders() []Downloader { return downloaders }

var downloaders = []Downloader{
	{
		Type:    "qbittorrent",
		Label:   "qBittorrent",
		Port:    "8080",
		Limiter: QBittorrent{},
		Test:    TestQBittorrent,
		Scheduler: SchedulerCopy{
			Feature: "Schedule the use of alternative rate limits",
			Short:   "alternative speed schedule",
			Steps: []string{
				"Open qBittorrent and go to **Tools** → **Options** → **Speed**.",
				"Under **Alternative Rate Limits**, untick **Schedule the use of alternative rate limits**.",
				"Click **Save**.",
			},
			Confirm:      "This turns off qBittorrent's alternative speed schedule. Your schedule times are kept, so you can turn it back on in qBittorrent.",
			ConfirmLabel: "Turn it off",
			Log:          "turned off qBittorrent's alternative speed schedule from AutoThrottle",
		},
	},
	{
		Type:     "transmission",
		Label:    "Transmission",
		Port:     "9091",
		RateNote: "Transmission counts a kB as 1,000 bytes, not 1,024, so it will show a slightly higher number on the client itself than you set here, such as 922 for 900.",
		Limiter:  Transmission{},
		Test:     TestTransmission,
		Scheduler: SchedulerCopy{
			Feature: "Scheduled times",
			Short:   "scheduled times for alternative speed",
			Steps: []string{
				"Open Transmission and go to **Preferences** → **Speed**.",
				"Under **Alternative Speed Limits**, untick **Scheduled times**.",
			},
			Confirm:      "This turns off Transmission's scheduled times for alternative speed. Your times are kept, so you can turn them back on in Transmission.",
			ConfirmLabel: "Turn it off",
			Log:          "turned off Transmission's scheduled times for alternative speed from AutoThrottle",
		},
	},
	{
		Type:         "deluge",
		Label:        "Deluge",
		Port:         "8112",
		PasswordOnly: true,
		Limiter:      Deluge{},
		Test: func(ctx context.Context, baseURL, _, password string) error {
			return TestDeluge(ctx, baseURL, password)
		},
		Scheduler: SchedulerCopy{
			Feature: "Scheduler plugin",
			Short:   "Scheduler plugin",
			Steps: []string{
				"Open Deluge and go to **Preferences** → **Plugins**.",
				"Untick **Scheduler**.",
				"Click **Apply**, then **OK**.",
			},
			Confirm:      "This disables Deluge's Scheduler plugin. Its schedule is kept, so you can enable the plugin again in Deluge. If the plugin had paused Deluge, AutoThrottle resumes it.",
			ConfirmLabel: "Disable the plugin",
			Log:          "disabled Deluge's Scheduler plugin from AutoThrottle",
		},
	},
}

func downloaderFor(dlType string) (Downloader, bool) {
	for _, d := range downloaders {
		if d.Type == dlType {
			return d, true
		}
	}
	return Downloader{}, false
}

// SupportedDownloaderType reports whether this build can control a
// download client type.
func SupportedDownloaderType(dlType string) bool {
	_, ok := downloaderFor(dlType)
	return ok
}

// DownloaderUsesUsername reports whether a download client type signs in
// with a username as well as a password.
func DownloaderUsesUsername(dlType string) bool {
	d, _ := downloaderFor(dlType)
	return !d.PasswordOnly
}

// TestDownloader runs the connection test for a downloader's type.
func TestDownloader(ctx context.Context, dlType, baseURL, username, password string) error {
	d, ok := downloaderFor(dlType)
	if !ok {
		return fmt.Errorf("unsupported downloader type %q", dlType)
	}
	return d.Test(ctx, baseURL, username, password)
}

// RateLimiterFor resolves a downloader's type to its implementation,
// or nil for an unsupported one.
func RateLimiterFor(downloaderType string) RateLimiter {
	d, _ := downloaderFor(downloaderType)
	return d.Limiter
}
