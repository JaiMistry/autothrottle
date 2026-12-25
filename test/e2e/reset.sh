#!/usr/bin/env bash
# Tears the e2e stack down and provisions it again from nothing.
#
# MEDIA=jellyfin|emby|plex picks the media server (default jellyfin),
# AT_IMAGE=<image> uses an image you already built instead of building
# AutoThrottle from this checkout, and E2E_LATEST=1 uses each server's
# latest release instead of the pinned one. Plex needs PLEX_E2E_TOKEN and
# PLEX_E2E_CLIENT_ID set (run.sh loads them).
set -euo pipefail
cd "$(dirname "$0")"

# E2E_LATEST=1 runs every server at its latest release, pulled fresh.
compose=(docker compose -f compose.yml)
policy=missing
if [ "${E2E_LATEST:-}" = 1 ]; then
  compose+=(-f compose.latest.yml)
  policy=always
fi
up=(up -d --pull never)

# Registries refuse a pull now and then: ghcr's "toomanyrequests" says to
# retry within milliseconds, then can go on refusing for minutes. So each
# image is pulled before `up` rather than let it fail the run, retrying
# with longer waits, and from Docker Hub when ghcr refuses one linuxserver
# publishes there too. AutoThrottle is built, not pulled.

# mirror_of prints a copy of an image published elsewhere, or nothing.
# Only linuxserver's are the same image on both (same digest); Jellyfin's
# ghcr build differs from the one pinned, so it has none.
mirror_of() {
  case "$1" in
    ghcr.io/linuxserver/*) echo "docker.io/linuxserver/${1#ghcr.io/linuxserver/}" ;;
  esac
}

pull_one() {
  local image=$1 mirror attempt
  if [ "$policy" = missing ] && docker image inspect "$image" >/dev/null 2>&1; then
    return 0
  fi
  mirror=$(mirror_of "$image")
  for attempt in 1 2 3; do
    docker pull --quiet "$image" >/dev/null && return 0
    if [ -n "$mirror" ] && docker pull --quiet "$mirror" >/dev/null; then
      echo "  $image refused; pulled the same image from Docker Hub"
      docker tag "$mirror" "$image"
      return 0
    fi
    if [ "$attempt" = 3 ]; then
      echo "  $image couldn't be pulled"
      return 1
    fi
    echo "  pulling $image failed (attempt $attempt of 3); retrying in $((attempt * 30)) s"
    sleep $((attempt * 30))
  done
}

pull_images() {
  local image failed=0
  for image in $("${compose[@]}" config --images); do
    case "$image" in autothrottle*) continue ;; esac # built, not pulled
    pull_one "$image" || failed=1
  done
  return "$failed"
}

export COMPOSE_PROFILES=jellyfin,emby,plex
"${compose[@]}" down --remove-orphans >/dev/null 2>&1 || true
# Jellyfin and Plex write their files as root, which a runner's own user
# can't remove — so the state is cleared from inside a container.
if [ -d .state ]; then
  docker run --rm --memory=64m -v "$PWD/.state:/state" alpine:3 \
    sh -c 'rm -rf /state/autothrottle /state/jellyfin /state/emby /state/plex /state/qbittorrent /state/transmission /state/deluge /state/env.json /state/plex-machine-id /state/plex-signins /state/media-version'
fi

export COMPOSE_PROFILES="${MEDIA:-jellyfin}"
python3 provision.py seed
if [ "${MEDIA:-}" = plex ]; then
  # Never echoed: it claims a server for the test account.
  PLEX_CLAIM="$(python3 provision.py claim)"
  export PLEX_CLAIM
fi
pull_images
if [ -n "${AT_IMAGE:-}" ]; then
  "${compose[@]}" "${up[@]}" --no-build
else
  "${compose[@]}" "${up[@]}" --build
fi
python3 provision.py configure || {
  echo; echo "--- ${MEDIA:-jellyfin} log ---"
  docker logs "e2e-${MEDIA:-jellyfin}" 2>&1 | tail -80
  exit 1
}
