package livetv

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/mediaproc"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// A producer can be replaced while the viewer still sees the last
// published picture. A clip in the replacement's format would switch the
// decoder twice. Use an actual encoded clip and its init as the channel.
func TestReconnectMatchesPublishedHEVC(t *testing.T) {
	m, ff := steadyBridgeTestManager(t)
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
			tl.inputHealth = func() (UpstreamHealth, bool) { return UpstreamHealth{Kind: "ts", Failed: true}, true }
			tl.noteInputFailure()
			for range 3 {
				now = now.Add(clip.dur + time.Millisecond*100)
				tl.tickLocked(now)
			}
			if tl.slateRuns != 1 || requested.video != "" || len(tl.window) != 4 {
				t.Fatalf("no channel picture repeated, requested %+v, pieces %d", requested, len(tl.window))
			}
			now = now.Add(clip.dur)
			tl.ingest(&ownedSegment{dur: clip.dur, ext: clip.ext, data: clip.data, mapRes: seg.mapRes, format: seg.format})
			if tl.slating != 0 || !tl.window[len(tl.window)-1].disc {
				t.Fatal("channel did not resume at a discontinuity")
			}
			media := append([]byte(nil), clip.init...)
			var end time.Duration
			for i, piece := range tl.window {
				media = append(media, piece.data...)
				if piece.mapRes != seg.mapRes || piece.disc && i != 4 {
					t.Fatal("decoder configuration changed")
				}
				if i > 0 && i < 4 && !piece.slate {
					t.Fatal("missing repeated picture")
				}
				if i == 0 {
					end = piece.dur
					continue
				}
				var at time.Duration
				if container == "ts" {
					first, _ := tsSegmentFirstPTS(seg.data)
					here, ok := tsSegmentFirstPTS(piece.data)
					if !ok || !bytes.Equal(readTSPictures(piece.data, "hevc").description, readTSPictures(seg.data, "hevc").description) {
						t.Fatal("missing description or timestamp")
					}
					at = tsTime(ptsDiff(here, first))
				} else {
					if !bytes.Equal(tl.resources[piece.mapRes].data, clip.init) {
						t.Fatal("init changed")
					}
					tracks, _ := transcode.ParseDASHInit(clip.init)
					for _, tr := range tracks {
						if tr.Kind != "video" {
							continue
						}
						first, _, _ := transcode.FMP4TrackSpan(seg.data, tr.ID, tr.DefaultDuration, 0)
						here, _, ok := transcode.FMP4TrackSpan(piece.data, tr.ID, tr.DefaultDuration, 0)
						if !ok {
							t.Fatal("no video")
						}
						at = time.Second * time.Duration(here-first) / time.Duration(tr.Timescale)
					}
				}
				if d := at - end; d > time.Millisecond || d < -time.Millisecond {
					t.Fatalf("piece %d at %s, want %s", i, at, end)
				}
				end += piece.dur
			}
			file := filepath.Join(t.TempDir(), "hold."+container)
			if err := os.WriteFile(file, media, 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := mediaproc.CommandContext(t.Context(), time.Minute, ff, "-v", "error", "-xerror", "-i", file, "-f", "null", "-").CombinedOutput(); err != nil {
				t.Fatalf("decode: %v %s", err, out)
			}
		})
	}
}
