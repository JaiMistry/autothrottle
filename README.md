<p align="center">
  <img src="internal/web/static/img/logo-mark.svg" width="160" height="160" alt="AutoThrottle logo">
</p>

<h1 align="center">AutoThrottle</h1>

<p align="center">
  <strong>Intelligently throttles download clients while a media server has active playback.</strong>
</p>

<p align="center">
  <a href="https://github.com/JaiMistry/autothrottle/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/JaiMistry/autothrottle/ci.yml?branch=main&label=build" alt="Build status"></a>
  <a href="https://codecov.io/gh/JaiMistry/autothrottle"><img src="https://codecov.io/gh/JaiMistry/autothrottle/branch/main/graph/badge.svg" alt="Coverage"></a>
  <a href="https://github.com/JaiMistry/autothrottle/releases/latest"><img src="https://img.shields.io/docker/v/jaimistry/autothrottle?sort=semver&label=version" alt="Latest version"></a>
  <a href="https://hub.docker.com/r/jaimistry/autothrottle"><img src="https://img.shields.io/docker/pulls/jaimistry/autothrottle" alt="Docker pulls"></a>
  <a href="https://hub.docker.com/r/jaimistry/autothrottle"><img src="https://img.shields.io/docker/image-size/jaimistry/autothrottle/latest?label=size" alt="Size"></a>
  <a href="https://ca.unraid.net/apps/autothrottle-0xufrs017fz9b0"><img src="https://img.shields.io/badge/Unraid-Community%20Apps-f15a2c" alt="Unraid Community Apps"></a>
</p>

AutoThrottle slows your download clients while playback is detected on your media server, and reverts them back to their normal speeds once playback ends. It utilizes the server's live feed so changes are detected in near real time. AutoThrottle is also pause- and autoplay-aware, ensuring that rate changes don't flip your downloads back on between episodes, and a paused stream reverts to default rates after a timeout. In addition, streams on your own network can be left out entirely. Throttling can also be globally toggled on or off when needed.

<p align="center">
  <img src=".github/assets/screenshots/dashboard-dark-light.png" width="100%" alt="The Dashboard in dark and light themes">
</p>
<p align="center">
  <img src=".github/assets/screenshots/connections-light.png" width="49%" alt="Connections">
  <img src=".github/assets/screenshots/login-dark.png" width="49%" alt="Sign-in">
</p>

## ⭐ Features

- **Live dashboard:** Reactive UI with real-time updates as they occur.
- **Near-real-time detection:** Listens to each server's live feed.
- **Autoplay-aware:** Back-to-back episodes being played will hold throttling, preventing unnecessary rate changes.
- **Pause-aware:** A paused stream stays throttled until a 30-minute timeout.
- **Local playback exemption:** Streams on your own network can be ignored, so only remote connections count.
- **Audio exemption:** Music, audiobooks and podcasts can be ignored, since they barely use any bandwidth.
- **Schedules:** Give a download client different speeds at different times, such as unlimited overnight.
- **Mappings:** Control which media servers throttle which download clients.
- **Restart/crash-safe:** Rates are reapplied on startup, so nothing stays stuck slow.
- **Throttle history:** A 7- and 30-day heatmap of when your downloads were held back.
- **Secure:** Credentials are encrypted with AES-256-GCM and kept out of the logs.
- **Lightweight:** A single distroless image with a minimal footprint.
- **Multiple platforms:** Available on [Linux](https://github.com/JaiMistry/autothrottle/releases/latest), [Docker](#docker-compose), [Unraid](https://ca.unraid.net/apps/autothrottle-0xufrs017fz9b0), and as a native [Windows](#windows) service.

<details>
<summary><strong>How AutoThrottle decides when to throttle</strong></summary>

### What counts as watching

A stream counts while it is playing, buffering or paused on a media server you've added and mapped to a download client. With the local playback exemption on, streams from your own network don't count, so only the ones using your internet connection do. With the audio exemption on, music, audiobooks and podcasts don't count either.

### How fast it notices

AutoThrottle holds a live connection to each server, and playback is detected in near real time. In addition, every 60 seconds it also re-reads each server's full session list, to catch anything the live feed missed.

### What it changes

While any server mapped to a download client has a stream that counts, that client runs at the assigned throttled rates. When playback has ended, default rates for that client are restored.

### Schedules

A download client can have time windows, each with its own days, times and rates. Outside every window, default rates apply. Each window also says what happens while someone's streaming: **Throttle** uses the throttled rates as usual, but never raises a window that's already slower, and **Don't throttle** leaves the window's rates alone. Times follow the `TZ` setting.

qBittorrent, Transmission and Deluge have their own schedulers, which would keep undoing AutoThrottle's, so theirs has to be off. AutoThrottle checks before you add a window and every minute after, and can turn it off for you. If someone turns it back on, the Dashboard says the schedule isn't applied until it's off again. Playback still throttles in the meantime.

### Pauses

A paused stream stays throttled, since the viewer is usually coming back. But servers keep paused sessions open for hours, so a stream that hasn't resumed for 30 minutes stops counting until playback is detected again. That clock also survives a restart of AutoThrottle.

### Between episodes

When a TV episode ends in its closing stretch (the last 5 minutes, or the last tenth for a long one), autoplay's next episode may start a few seconds later. So the throttle holds for 30 seconds instead of lifting, and the Dashboard says it's waiting on the next episode. If the next one starts, nothing changes. If it doesn't, default rates return when the 30 seconds are up. There's no hold after a film, an episode stopped partway, or a show's last episode, because nothing would autoplay after them.

### When something goes wrong

If a download client can't be reached, AutoThrottle keeps retrying, sooner at first and then every couple of minutes, and applies the right rates as soon as it answers. When AutoThrottle restarts, it re-applies whatever should be in force. Every throttle and restore is logged with what caused it.

### Overriding it

Disable throttling puts every client back to its default rates straight away and keeps them there, even across restarts, until you resume. Schedules wait too. On Windows, Exit in the tray icon also restores default rates before AutoThrottle stops.

</details>

## 🧩 Supported applications

| | Media server | Version |
|:-:|---|---|
| <a href="https://www.plex.tv"><img src=".github/assets/logos/plex.svg" width="18" height="18" alt="Plex Media Server"></a> | Plex Media Server | 1.43+ |
| <a href="https://jellyfin.org"><img src=".github/assets/logos/jellyfin.svg" width="18" height="18" alt="Jellyfin"></a> | Jellyfin | 10.11+ |
| <a href="https://emby.media"><img src=".github/assets/logos/emby.svg" width="18" height="18" alt="Emby"></a> | Emby | 4.9+ |

| | Download client | Version |
|:-:|---|---|
| <a href="https://www.qbittorrent.org"><img src=".github/assets/logos/qbittorrent.svg" width="18" height="18" alt="qBittorrent"></a> | qBittorrent | 5.2+ |
| <a href="https://transmissionbt.com"><img src=".github/assets/logos/transmission.svg" width="18" height="18" alt="Transmission"></a> | Transmission | 4.1+ |
| <a href="https://deluge-torrent.org"><img src=".github/assets/logos/deluge.svg" width="18" height="18" alt="Deluge"></a> | Deluge | 2.1+ |

## 🚀 Quick start

### Docker Compose

```yaml
services:
  autothrottle:
    image: jaimistry/autothrottle:latest
    container_name: autothrottle
    environment:
      - PUID=1000
      - PGID=1000
      - TZ=America/Los_Angeles
    volumes:
      - ./data:/data
    ports:
      - "7676:7676"
    restart: unless-stopped
```

### Docker run

```sh
docker run -d \
  --name autothrottle \
  -e PUID=1000 \
  -e PGID=1000 \
  -e TZ=America/Los_Angeles \
  -v ./data:/data \
  -p 7676:7676 \
  --restart unless-stopped \
  jaimistry/autothrottle:latest
```

### Windows

Download and run `AutoThrottle-Setup-<version>.exe` from the [latest release](https://github.com/JaiMistry/autothrottle/releases/latest).

## ⚙️ Environment variables

All are optional.

| Variable | Default | What it does |
|---|---|---|
| `TZ` | `America/Los_Angeles` | Time zone for timestamps. |
| `PUID` | `1000` | User that owns the data folder. |
| `PGID` | `1000` | Group that owns the data folder. |
| `AUTH_USERNAME` | | Sign-in username from the environment instead of creating an account. Set with `AUTH_PASSWORD`. |
| `AUTH_PASSWORD` | | Sign-in password from the environment. Set with `AUTH_USERNAME`. |
| `AUTH_DISABLED` | `false` | Turns off sign-in. Only use this behind a proxy that handles it. |
| `TRUSTED_PROXIES` | | Your reverse proxy's IP address or range, such as `172.18.0.0/16`. Sign-in attempts are then limited per visitor instead of all sharing the proxy's limit. Separate several with commas. |

## 🛠️ First-time setup

Open `http://<your-server>:7676` and create your account. Everything else
happens on the **Configuration** page:

1. **Add a media server** with its URL and token or API key. For Plex you can
   sign in with your Plex account instead of pasting a token.
2. **Add a download client** with two pairs of rates:
   - **Default rates**, applied when nothing is playing.
   - **Throttled rates**, applied while a mapped server is playing.

   Rates are in KB/s, and `0` means unlimited.
3. **Map them.** Choose which media servers throttle which download clients.

## License

[GPL-3.0](LICENSE)

<p align="center"><sub>Made with ❤️ by <a href="https://github.com/JaiMistry">JaiMistry</a></sub></p>
