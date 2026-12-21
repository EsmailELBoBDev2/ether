package playback

import (
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestEventSnapshotPreservesPlaybackSourceKind(t *testing.T) {
	now := time.Now()
	manager := &Manager{now: func() time.Time { return now }}
	var event Event
	unsubscribe := manager.Subscribe(func(ev Event) { event = ev })
	defer unsubscribe()

	for _, tc := range []struct {
		event string
		err   error
		rel   core.Release
		want  string
	}{
		{"start", nil, core.Release{NZBRef: "credential-bearing reference"}, core.PlaybackSourceUsenet},
		{"stop", nil, core.Release{Protocol: core.ProtocolTorrent}, core.PlaybackSourceTorrent},
		{"error", errors.New("stream stopped"), core.Release{NZBRef: "credential-bearing reference"}, core.PlaybackSourceUsenet},
		{"start", nil, core.Release{Protocol: core.ProtocolHTTP}, ""},
	} {
		t.Run(tc.event+"/"+tc.want, func(t *testing.T) {
			s := &session{
				startedAt: now,
				cur: &generation{
					res: &core.Resolution{Release: tc.rel},
					src: &fakeSource{rel: mkv("Movie.1080p", 128<<10, time.Minute)},
				},
			}
			manager.emitEvent(tc.event, s, tc.err)
			snapshot := event.Session
			if event.Kind != tc.event || snapshot == nil {
				t.Fatalf("received %+v, expected a %s snapshot", event, tc.event)
			}
			if snapshot.Source != nil || snapshot.Resolution != nil {
				t.Fatal("playback event kept the live source or resolution")
			}
			if display := snapshot.PlaybackSource; display == nil || display.SourceKind != tc.want {
				t.Fatalf("playback source display = %+v, want source kind %q", display, tc.want)
			}
		})
	}
}
