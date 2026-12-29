package livetv

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// The TX1 asks one second after each two-second publication. At the last
// look it has a single unfetched cut. The following reload was too late.
func TestHEVCHoldAtLastLook(t *testing.T) {
	m, _ := steadyBridgeTestManager(t)
	s := testService(t, Options{Transcoder: m})
	clip, err := s.encodeSlate(t.Context(), Channel{ID: "test"}, slateProfile{container: "fmp4", video: "hevc", fps: 25, width: 320, height: 180, audio: "aac", channels: 2, sampleRate: 48000, segment: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for _, late := range []bool{false, true} {
		now := time.Unix(1_000_000, 0)
		tl := newOwnedTimeline("test", slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(slateProfile) *slateClip { t.Fatal("card"); return nil })
		tl.setRelayOutputDeadline(false, true, true)
		tl.rebaseMedia = true
		tl.stopRecovery = func() { t.Fatal("ended") }
		tl.addResource("source", clip.init, "video/mp4")
		health := UpstreamHealth{Kind: "ts", Connected: true, LiveSocket: true}
		tl.inputHealth = func() (UpstreamHealth, bool) { return health, true }
		media := func() { tl.ingest(&ownedSegment{dur: 2 * time.Second, ext: "m4s", mapRes: "source", data: clip.data}) }
		look := func() {
			tl.render(func(int64, string) string { return "piece" }, func(string) string { return "init" })
		}
		fetch := func(seq int64) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, _, err := tl.segment(ctx, seq); err != nil {
				t.Fatal(err)
			}
		}
		for seq := range 3 {
			media()
			now = now.Add(1100 * time.Millisecond)
			look()
			fetch(int64(seq))
			now = now.Add(900 * time.Millisecond)
		}
		media()
		last := now
		for range 11 {
			now = now.Add(100 * time.Millisecond)
			if !late {
				health.DataAge = now.Sub(last)
			}
			tl.tickLocked(now)
		}
		look()
		fetch(3)
		if late {
			now = last.Add(3 * time.Second)
			tl.tickLocked(now)
			media()
			if tl.slateSegments != 0 {
				t.Fatal("a cut one second late got a hold while pictures arrived")
			}
		} else {
			if tl.slateSegments != 1 {
				t.Fatalf("last look at %v found no hold before sound ran out", now.Sub(last))
			}
			fetch(4)
		}
	}
}
