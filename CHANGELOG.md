# Changelog

All notable changes to AutoThrottle are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/2.0.0/),
and AutoThrottle adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Schedules for download clients: time windows with their own rates, with or without throttling while someone's streaming. The client's own scheduler has to be off, and AutoThrottle can turn it off for you.
- "Use alternative speed while throttling" for qBittorrent and Transmission, off by default.
- Disable throttling can end by itself at a time you choose.
- The database is copied to `autothrottle-before-upgrade.db` before an update changes it.
- Closing a media server or download client with unsaved changes now asks before discarding them.
- A short message confirms when a media server or download client is added, saved or deleted.

### Changed

- Saving a download client now tests its connection, and keeps your settings even if the test fails.
- Buttons are easier to see, and mappings set to Throttle are yellow.
- The Dashboard's lists show two rows and scroll for the rest.

### Fixed

- A media server that goes offline while nothing is playing now shows as unreachable.
- Ignoring local network playback now goes by the local networks set in Jellyfin or Emby, if there are any.
- The Logs page now warns when Jellyfin sees several devices at one address, and says how to fix it.
- The sidebar, and the total above Throttle History, no longer jump as they animate.
- The Logs page now says when default rates came back because throttling was disabled.
- The banner now says which day throttling was disabled, not only the time.

## [1.2.2] - 2026-12-21

### Fixed

- qBittorrent no longer bans AutoThrottle's address after its password changes. AutoThrottle now keeps one signed-in session instead of signing in for every change, and a password qBittorrent rejects isn't sent again until it's updated in Configuration or a connection test passes.

### Security

- Sign-in attempts are now limited per visitor's address instead of across everyone, so someone guessing can't lock you out, and only failed attempts count. Behind a reverse proxy, set the new `TRUSTED_PROXIES` to your proxy's address or range so each visitor gets their own limit.

## [1.2.1] - 2026-12-15

### Fixed

- A download client's rate fields now refuse a negative or non-numeric value instead of saving it as unlimited, and the form warns while both throttled rates are 0, since throttling then slows nothing.
- A media server that stops answering altogether now shows on the Dashboard as unreachable, holding the throttle from the last playback seen, instead of still reading Playing.
- A connection test against a slow server no longer ends without a result when it takes close to its full ten seconds.
- Transmission's limits now match qBittorrent's and Deluge's for the same rate. Transmission counts a kB as 1,000 bytes rather than 1,024, so its limits used to come out about 2% lower. Its own interface now shows the converted figure, such as 1,024 kB/s for 1,000 KB/s, and a hint on the downloader form explains why.
- The Dashboard's session timer now appears as soon as playback throttles the first download client, instead of only once the slowest one has answered.

### Security

- [GO-2026-7037]: excessive allocations in media type parsing in net/http, net/http/httputil, and mime/multipart → closed by updating Go to 1.27.5. ([#36])
- [GO-2026-7038]: excessive memory consumption from unused JSON errors in decoding in encoding/json → closed by updating Go to 1.27.5. ([#36])
- [GO-2026-7039]: small field names can pin large Content-Disposition headers in memory in mime/multipart → closed by updating Go to 1.27.5. ([#36])
- [GO-2026-7049]: HTTPS proxy HTTP/2 connection pooled under target authority in net/http → closed by updating Go to 1.27.5. ([#36])
- [GO-2026-7051]: excessive CPU consumption in IDNA processing in net/http → closed by updating Go to 1.27.5. ([#36])
- [GO-2026-7052]: excessive CPU usage in ReverseProxy when forwarding many trailers in net/http/httputil → closed by updating Go to 1.27.5. ([#36])

## [1.2.0] - 2026-12-02

### Added

- Each media server can ignore audio-only playback (music, audiobooks and podcasts), which barely uses bandwidth, so it doesn't throttle your download clients. It's off until you turn it on. ([#29])

### Changed

- Moving between pages fades the new page in instead of snapping to it, and on phones the menu slides away as it should.
- With sign-in turned off, About now just says "disabled", in red.
- Running under Podman, About's Runtime now says podman, as it says docker under Docker.

### Fixed

- A download client no longer ends up with the wrong limits when playback starts and stops within moments of each other.
- Turning off or deleting a download client while it's throttled now puts its default limits back, instead of leaving it throttled.
- Changing a download client's address, type or login now applies its current limits there straight away, instead of at the next playback change.

## [1.1.3] - 2026-11-16

### Security

- [GO-2026-6859]: HTTP/1 server crash due to MaxBytesReader header race in net/http → closed by updating Go to 1.27.4. ([e47ea62])

## [1.1.2] - 2026-11-03

### Fixed

- The Throttle History dates are no longer partly hidden under the first hour's cells on phones.

## [1.1.1] - 2026-10-22

### Fixed

- Signing in with Plex no longer leaves an empty gap under the button once it has signed in.
- A Plex app that keeps reporting a paused stream Plex has already dropped no longer switches throttling on and off every minute while nothing is playing.
- A media server already added under another address, such as its IP and its hostname, is now refused instead of having its streams counted twice.

## [1.1.0] - 2026-10-19

### Added

- **Deluge integration**: Deluge 2.1+ is now supported alongside qBittorrent and Transmission. ([#6])
- **Windows installer**: AutoThrottle now runs natively on Windows 10 and 11 (x64 and Arm) as a background service.
- **Unraid Community Apps**: Now available to [install](https://ca.unraid.net/apps/autothrottle-0xufrs017fz9b0) on Unraid as a community app.
- **Autoplay-aware throttling**: Back-to-back episodes being played will hold throttling, preventing unnecessary rate changes.

### Changed

- The address field now suggests the standard port for each client and server type.
- Following an expired or old link while signed out now redirects to the sign-in page instead of a 404 error.

### Fixed

- Sensitive credentials and tokens are only sent to the entered address, never to external redirects.
- The status beside the Dashboard title and its Disable/Resume button now update live.
- Editing a saved connection no longer requires a new test unless the address or credentials have changed.
- Connection errors wrap cleanly instead of splitting words and addresses.

## [1.0.1] - 2026-10-14

### Changed

- Load the sign-in page when a session expires instead of showing it inside the app
- Highlight a throttle stretch's hours on hover and show its whole time in the tooltip

## [1.0.0] - 2026-10-10

Initial release.

[Unreleased]: https://github.com/JaiMistry/autothrottle/compare/v1.2.2...HEAD
[1.2.2]: https://github.com/JaiMistry/autothrottle/compare/v1.2.1...v1.2.2
[1.2.1]: https://github.com/JaiMistry/autothrottle/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/JaiMistry/autothrottle/compare/v1.1.3...v1.2.0
[1.1.3]: https://github.com/JaiMistry/autothrottle/compare/v1.1.2...v1.1.3
[1.1.2]: https://github.com/JaiMistry/autothrottle/compare/v1.1.1...v1.1.2
[1.1.1]: https://github.com/JaiMistry/autothrottle/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/JaiMistry/autothrottle/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/JaiMistry/autothrottle/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/JaiMistry/autothrottle/releases/tag/v1.0.0
[#6]: https://github.com/JaiMistry/autothrottle/issues/6
[#29]: https://github.com/JaiMistry/autothrottle/issues/29
[e47ea62]: https://github.com/JaiMistry/autothrottle/commit/e47ea620f51794f1491422bfd85687f848831e16
[GO-2026-6859]: https://pkg.go.dev/vuln/GO-2026-6859
[GO-2026-7037]: https://pkg.go.dev/vuln/GO-2026-7037
[GO-2026-7038]: https://pkg.go.dev/vuln/GO-2026-7038
[GO-2026-7039]: https://pkg.go.dev/vuln/GO-2026-7039
[GO-2026-7049]: https://pkg.go.dev/vuln/GO-2026-7049
[GO-2026-7051]: https://pkg.go.dev/vuln/GO-2026-7051
[GO-2026-7052]: https://pkg.go.dev/vuln/GO-2026-7052
[#36]: https://github.com/JaiMistry/autothrottle/pull/36
