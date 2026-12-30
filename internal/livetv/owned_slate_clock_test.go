package livetv

import (
	"bytes"
	"log/slog"
	"testing"
	"time"
)

// The copied channel has two frames of decode lead. The independently
// encoded reconnect screen starts at 1.4 s with no reordered frames.
// A demuxer reading the TS across the two HLS discontinuities must not
// see a clock reset (or mistake it for a 33-bit wrap).
func TestRelaySlateKeepsTransportClock(t *testing.T) {
	const frame = 1800 // 50 fps
	piece := func(start, lead int64, frames int) []byte {
		g := tsGen{cc: map[int]byte{}, ac3: true}
		b := g.psi()
		for i := range frames {
			pts := start + int64(i)*frame
			dts := pts - lead
			b = append(b, g.pkt(0x100, true, pcrField(dts-63000), pesHeader(0xe0, pts, dts))...)
			b = append(b, g.pkt(0x101, true, nil, pesHeader(0xbd, pts, pts))...)
		}
		return b
	}
	const cut = 1500 * time.Millisecond
	for _, start := range []int64{208 * 90000, tsClockWrap - 2*90000} {
		now := time.Unix(1000000, 0)
		slate := &slateClip{data: piece(126000, 0, 100), ext: "ts", dur: 2 * time.Second}
		original := bytes.Clone(slate.data)
		tl := newOwnedTimeline("test", slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(slateProfile) *slateClip { return slate })
		tl.rebaseMedia = true
		tl.expectStart(1, 2*time.Second)
		media := func(i int64) *ownedSegment {
			return &ownedSegment{data: piece(start+i*75*frame, 2*frame, 75), ext: "ts", dur: cut}
		}
		tl.ingest(media(0))
		for range 2 {
			now = now.Add(2 * time.Second)
			if !tl.publishSlateLocked() {
				t.Fatal("missing slate")
			}
		}
		tl.ingest(media(1))
		tl.ingest(media(2))
		if !bytes.Equal(original, slate.data) {
			t.Fatal("rewrote shared slate")
		}
		now = now.Add(2 * time.Second)
		if !tl.publishSlateLocked() {
			t.Fatal("missing second reconnect")
		}
		tl.ingest(media(3))
		target, segs := parseOwned(t, []byte(renderOwnedPlaylist(tl)))
		if target != 2 || len(segs) != 7 {
			t.Fatalf("unexpected list %d %+v", target, segs)
		}
		cc := map[int]byte{}
		var prev dvrTSClockRange
		for i, s := range tl.window {
			if segs[i].seq != int64(i) || segs[i].discSeq != []int64{0, 1, 1, 2, 2, 3, 4}[i] {
				t.Fatal(segs)
			}
			clock, ok := dvrTSTiming(s.data, s.dur)
			audio, sound := dvrPESTiming(s.data, "audio", s.dur)
			if !ok || !sound || !clock.hasPCR || clock.firstPTS != audio.firstPTS {
				t.Fatalf("segment %d: %+v %+v", i, clock, audio)
			}
			if i > 0 {
				if gap := tsClockDistance(clock.firstPTS, prev.endPTS); gap < 0 || gap > 2*frame || tsClockDistance(clock.firstDTS, prev.lastDTS) <= 0 || tsClockDistance(clock.firstPCR, prev.lastPCR) <= 0 {
					t.Fatalf("segment %d: clock jumped %d ticks: %+v -> %+v", i, gap, prev, clock)
				}
			}
			prev = clock
			for b := s.data; len(b) >= tsPacket; b = b[tsPacket:] {
				id := pid(b)
				if last, ok := cc[id]; ok && b[3]&15 != (last+1)&15 {
					t.Fatalf("segment %d PID %d: continuity %d -> %d", i, id, last, b[3]&15)
				}
				cc[id] = b[3] & 15
			}
		}
		next := media(4)
		next.disc = true
		tl.ingest(next)
		if !bytes.Equal(next.data, media(4).data) {
			t.Fatal("slate shift leaked into another span")
		}
	}

	// A passthrough has no relay clock. A damaged or encrypted cut also
	// cannot anchor the slate. Leave the next programme cut intact.
	for _, mode := range []string{"passthrough", "missing", "encrypted"} {
		now := time.Unix(1000000, 0)
		clip := &slateClip{data: piece(126000, 0, 100), ext: "ts", dur: 2 * time.Second}
		tl := newOwnedTimeline(mode, slog.New(slog.DiscardHandler), func() time.Time { return now }, 0, func(slateProfile) *slateClip { return clip })
		tl.rebaseMedia = mode != "passthrough"
		tl.expectStart(1, 2*time.Second)
		last := &ownedSegment{ext: "ts", dur: cut, data: piece(208*90000, 0, 75)}
		switch mode {
		case "missing":
			last.data = nil
		case "encrypted":
			last.key.method = "AES-128"
		}
		tl.ingest(last)
		if !tl.publishSlateLocked() {
			t.Fatal("missing slate")
		}
		next := &ownedSegment{ext: "ts", dur: cut, data: piece(210*90000, 0, 75)}
		tl.ingest(next)
		if !bytes.Equal(next.data, piece(210*90000, 0, 75)) {
			t.Fatalf("%s: rebased without an anchor", mode)
		}
	}
}
