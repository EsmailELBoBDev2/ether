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
			for range 11 {
				now = now.Add(100 * time.Millisecond)
				tl.tickLocked(now)
			}
			look()
			fetch(int64(seq))
			for range 9 {
				now = now.Add(100 * time.Millisecond)
				tl.tickLocked(now)
			}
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

// A shared timeline sees the union of the players' requests.
func TestHEVCHoldReaders(t *testing.T) {
	for _, mode := range []string{"two", "slow", "stock", "burst2", "burst4", "burst6"} {
		t.Run(mode, func(t *testing.T) {
			start := time.Unix(1_000_000, 0)
			now := start
			tl := newOwnedTimeline("test", slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(slateProfile) *slateClip { t.Fatal("card"); return nil })
			tl.setRelayOutputDeadline(false, true, true)
			tl.expectStart(1, 2*time.Second)

			h := UpstreamHealth{Kind: "ts", Connected: true, LiveSocket: true, StallAfter: 2 * time.Second}
			tl.inputHealth = func() (UpstreamHealth, bool) { return h, true }
			media := func() { tl.ingest(&ownedSegment{dur: 2 * time.Second, ext: "ts", data: []byte{1}}) }
			look := func() {
				// Isolate scheduling from the decoder. A usable source picture is ready.
				tl.heldPicture = &slateClip{ext: "ts", dur: 2 * time.Second, data: make([]byte, tsPacket)}
				tl.holdChecked = true
				tl.holdAtLookLocked(now)
				tl.looked = now
				tl.heldPicture = nil
				tl.holdChecked = false
			}
			fetch := func(seq int64) {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if _, _, err := tl.segment(ctx, seq); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "stock" {
				for i := range 3 {
					media()
					if i < 2 {
						now = now.Add(2 * time.Second)
					}
				}
				look()
				for i := range 3 {
					fetch(int64(i))
				}
				for i := 1; i <= 30; i++ {
					now = now.Add(100 * time.Millisecond)
					h.DataAge = time.Duration(i) * 100 * time.Millisecond
					tl.tickLocked(now)
					if i == 20 {
						h.Failed = true
						look()
						h.Failed = false
					}
				}
				h.DataAge = 0
				h.Failed = false
				media()
				if tl.slateSegments != 0 {
					t.Fatal("held while six seconds of sound still covered three seconds of silence")
				}
				return
			}
			if mode[:1] == "b" {
				gap := time.Duration(mode[5]-'0') * time.Second
				h.StallAfter = max(h.StallAfter, gap*3/2)
				var seq int64
				for at := time.Duration(0); at < 10*time.Minute; at += 100 * time.Millisecond {
					now = start.Add(at)
					h.DataAge = at % gap
					if at%(2*time.Second) == 0 {
						media()
					}
					tl.tickLocked(now)
					if at%(2*time.Second) == 1100*time.Millisecond {
						look()
						if tl.slateSegments != 0 || liveInputOutage(h, tl.target) {
							t.Fatalf("healthy burst %v got hold at %v", gap, at)
						}
						fetch(seq)
						seq++
					}
				}
				return
			}
			for i := 0; i <= 91; i++ {
				now = start.Add(time.Duration(i) * 100 * time.Millisecond)
				if i%20 == 0 {
					media()
				}
				if i > 80 {
					h.DataAge = now.Sub(start.Add(8 * time.Second))
				}
				tl.tickLocked(now)
				if i == 11 || i == 31 || i == 51 || mode == "two" && (i == 61 || i == 71 || i == 81) {
					look()
					fetch(int64((i - 10) / 20))
				}
			}
			look()
			if tl.slateSegments != 1 {
				t.Fatalf("missing hold for %s at last reload", mode)
			}
			fetch(5)
		})
	}
}
