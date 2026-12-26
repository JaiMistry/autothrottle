package clients

import (
	"context"
	"strconv"
)

// Limits is a download and upload rate pair in KB/s; 0 is unlimited.
type Limits struct {
	DownloadKBps, UploadKBps int64
}

// String is the pair as the Logs write it: "↑ 800 / ↓ 4,000 KB/s".
func (l Limits) String() string {
	if l.DownloadKBps == 0 && l.UploadKBps == 0 {
		return "Unlimited"
	}
	side := func(kbps int64) string {
		if kbps == 0 {
			return "unlimited"
		}
		digits := strconv.FormatInt(kbps, 10)
		for i := len(digits) - 3; i > 0; i -= 3 {
			digits = digits[:i] + "," + digits[i:]
		}
		return digits
	}
	return "↑ " + side(l.UploadKBps) + " / ↓ " + side(l.DownloadKBps) + " KB/s"
}

// Lower is the stricter of two pairs, each direction on its own.
func (l Limits) Lower(other Limits) Limits {
	lower := func(a, b int64) int64 {
		if a == 0 || b != 0 && b < a {
			return b
		}
		return a
	}
	return Limits{DownloadKBps: lower(l.DownloadKBps, other.DownloadKBps), UploadKBps: lower(l.UploadKBps, other.UploadKBps)}
}

// SchedulerSwitch is a download client whose own speed scheduler can be
// seen and turned off. Left on, it and AutoThrottle's time windows would
// keep undoing each other.
type SchedulerSwitch interface {
	SchedulerOn(ctx context.Context, baseURL, username, password string) (bool, error)
	// TurnOffScheduler keeps the client's schedule, so it can be turned back
	// on there. The client's ordinary limits apply again after it.
	TurnOffScheduler(ctx context.Context, baseURL, username, password string) error
}

// SchedulerSwitchFor resolves a downloader's type to its SchedulerSwitch,
// or nil when AutoThrottle can't tell.
func SchedulerSwitchFor(downloaderType string) SchedulerSwitch {
	s, _ := RateLimiterFor(downloaderType).(SchedulerSwitch)
	return s
}

// AlternativeSpeeder is a download client with a second set of limits it
// can switch to, which its own page shows.
type AlternativeSpeeder interface {
	// SetAlternative sets the ordinary limits, and with alternative given,
	// sets those and switches to them. Without, it switches back.
	SetAlternative(ctx context.Context, baseURL, username, password string, normal Limits, alternative *Limits) error
}

// AlternativeSpeederFor resolves a downloader's type to its
// AlternativeSpeeder, or nil when it has no alternative speed.
func AlternativeSpeederFor(downloaderType string) AlternativeSpeeder {
	a, _ := RateLimiterFor(downloaderType).(AlternativeSpeeder)
	return a
}

// HasAlternativeSpeed reports whether a download client type has a second
// set of limits it can switch to.
func HasAlternativeSpeed(downloaderType string) bool {
	return AlternativeSpeederFor(downloaderType) != nil
}

// SchedulerCopy is what the page says about a client's own scheduler, in
// the client's words.
type SchedulerCopy struct {
	Label   string // the client
	Feature string // the setting, as the client names it
	Short   string // what the dialog's title turns off
	// Steps are how to turn it off by hand. **Bold** is a name on screen.
	Steps        []string
	Confirm      string
	ConfirmLabel string
	Log          string
}

// SchedulerCopyFor is the wording for a downloader's type.
func SchedulerCopyFor(downloaderType string) SchedulerCopy { return schedulerCopy[downloaderType] }

var schedulerCopy = map[string]SchedulerCopy{
	"qbittorrent": {
		Label:   "qBittorrent",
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
	"transmission": {
		Label:   "Transmission",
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
	"deluge": {
		Label:   "Deluge",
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
}
