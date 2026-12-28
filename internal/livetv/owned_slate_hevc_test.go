package livetv

import (
	"log/slog"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// A producer can be replaced while the viewer still sees the last
// published picture. A clip in the replacement's format would switch the
// decoder twice. Use an actual encoded clip and its init as the channel.
func TestReconnectMatchesPublishedHEVC(t *testing.T) {
	m, _ := steadyBridgeTestManager(t)
	s := testService(t, Options{Transcoder: m})
	c := Channel{ID: "test", Name: "Test"}
	for _, container := range []string{"ts", "fmp4"} {
		t.Run(container, func(t *testing.T) {
			want := slateProfile{channel: c.ID, video: "hevc", width: 320, height: 180, fps: 25, audio: "aac", sampleRate: 48000, channels: 2, container: container, segment: 2 * time.Second}
			clip, err := s.encodeSlate(t.Context(), c, want)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(1000000, 0)
			var requested slateProfile
			tl := newOwnedTimeline(c.ID, slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(p slateProfile) *slateClip { requested = p; return clip })
			tl.stopRecovery = func() { t.Error("viewer lost channel") }
			tl.setHint(slateProfileFromInfo(c.ID, &core.MediaInfo{Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 640, Height: 360}}}, container))
			tl.setRelayOutputDeadline(false, true, false)
			seg := &ownedSegment{dur: clip.dur, ext: clip.ext, data: clip.data, mapRes: clip.initRes}
			if container == "ts" {
				seg.format = inspectTS(clip.data)
			} else {
				tl.addResource("source", clip.init, "video/mp4")
				seg.mapRes = "source"
			}
			tl.rebaseMedia = true
			tl.ingest(seg)
			if p := tl.slateProfileLocked(); p.video != want.video || p.width != want.width || p.height != want.height || p.audio != want.audio || p.channels != want.channels {
				t.Errorf("reconnect format %+v, channel %+v", p, want)
			}
			tl.warmSlate()
			if requested.video != "" {
				t.Fatal("requested a card for HEVC")
			}
		})
	}
}
