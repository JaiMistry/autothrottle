package clients

import (
	"context"
	"testing"
)

func track(key, state string) map[string]any {
	return map[string]any{
		"sessionKey": key, "type": "track", "title": "Song", "grandparentTitle": "Artist",
		"viewOffset": 1000, "duration": 200000,
		"Player": map[string]any{"state": state, "local": false, "title": "Phone", "device": "iPhone"},
	}
}

// With audio ignored, a Plex track never starts, through notifications
// or the snapshot, while video still does. Off, a track counts as before.
func TestPlexWatcherSkipsAudioPlayback(t *testing.T) {
	server := newFakePlex(t)
	server.set(track("song", "playing"), episode("show", "playing", false))
	ctx := context.Background()

	w := NewPlexWatcher(server.URL, "tok", false)
	w.SkipAudioPlayback = true
	w.handleMessage(ctx, []byte(playing("song", "playing", 1000)))
	noEvent(t, w)
	w.handleMessage(ctx, []byte(playing("show", "playing", 1000)))
	if e := nextEvent(t, w); !e.Active || e.Key != "show" {
		t.Fatalf("video with audio ignored: %+v", e)
	}
	got, err := w.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "show" {
		t.Errorf("snapshot %+v, want only the episode", got)
	}

	off := NewPlexWatcher(server.URL, "tok", false)
	off.handleMessage(ctx, []byte(playing("song", "playing", 1000)))
	if e := nextEvent(t, off); !e.Active || e.Key != "song" {
		t.Errorf("track with audio counted: %+v", e)
	}
}

// Both exemptions on: a local video and a remote track are both left out.
func TestPlexWatcherCombinesExemptions(t *testing.T) {
	server := newFakePlex(t)
	server.set(track("song", "playing"), episode("lan", "playing", true), episode("remote", "playing", false))
	w := NewPlexWatcher(server.URL, "tok", true)
	w.SkipAudioPlayback = true
	got, err := w.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "remote" {
		t.Errorf("snapshot %+v, want only the remote episode", got)
	}
}

// Jellyfin and Emby: music, audiobooks and podcasts are audio by their
// media type or item type; a music video is video.
func TestEmbyActiveSetSkipsAudio(t *testing.T) {
	item := func(id, itemType, mediaType string) embySession {
		s := playingSession(id, "8.8.8.8")
		s.NowPlayingItem.Type, s.NowPlayingItem.MediaType = itemType, mediaType
		return s
	}
	sessions := []embySession{
		item("song", "Audio", "Audio"),
		item("book", "AudioBook", ""),
		item("podcast", "Episode", "Audio"),
		item("musicvideo", "MusicVideo", "Video"),
		item("movie", "Movie", "Video"),
	}
	for _, flavor := range []embyFlavor{flavorJellyfin, flavorEmby} {
		w := newEmbyWatcher(flavor, "http://x", "k", false)
		w.SkipAudioPlayback = true
		got := w.activeSet(context.Background(), sessions)
		_, hasVideo := got["musicvideo"]
		_, hasMovie := got["movie"]
		if len(got) != 2 || !hasVideo || !hasMovie {
			t.Errorf("%s with audio ignored: got %v, want the music video and the movie", flavor.name, got)
		}

		w.SkipAudioPlayback = false
		if got := w.activeSet(context.Background(), sessions); len(got) != len(sessions) {
			t.Errorf("%s with audio counted: got %d sessions, want %d", flavor.name, len(got), len(sessions))
		}
	}
}
