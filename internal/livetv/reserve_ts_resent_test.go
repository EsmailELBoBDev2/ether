package livetv

import (
	"encoding/binary"
	"testing"
	"time"
)

// showing is a connection that sends the programme's pictures from one on, on a
// clock of its own. Every picture carries its number unless it is a still image.
func showing(from, to int, clock int64, still bool) []byte {
	g := &tsGen{cc: map[int]byte{}, dts: clock, frame: from, gop: 12, audioLead: -1800}
	var out []byte
	for n := from; n < to; n++ {
		frame := g.next()
		for i := 0; i < len(frame) && !still; i += tsPacket {
			if p := frame[i : i+tsPacket]; pid(p) == g.video() && p[1]&0x40 == 0 {
				binary.BigEndian.PutUint64(p[payloadAt(p):], uint64(n)+1)
			}
		}
		out = append(out, frame...)
	}
	return out
}

// shownPictures reads the numbers of the pictures in out, and checks that picture and
// sound go on without a step back or a hole.
func shownPictures(t *testing.T, out []byte) []int {
	t.Helper()
	var shown []int
	last := map[int]int64{}
	for i, s := range scanOut(t, out) {
		p := out[i*tsPacket : (i+1)*tsPacket]
		if s.pid == 0x100 && !s.pusi && s.payload {
			shown = append(shown, int(binary.BigEndian.Uint64(p[payloadAt(p):]))-1)
		}
		if !s.hasTS {
			continue
		}
		if before, ok := last[s.pid]; ok && (s.dts <= before || s.pid == 0x100 && s.dts != before+3600) {
			t.Fatalf("stream %#x goes from %d to %d after picture %v", s.pid, before, s.dts, shown[max(0, len(shown)-3):])
		}
		last[s.pid] = s.dts
	}
	return shown
}

// A provider begins each connection with what it sent of late, on a clock that starts
// anew. Nobody sees those pictures a second time, and none is missing.
func TestTSSpliceKnowsResentPicturesOnAnotherClock(t *testing.T) {
	for name, tc := range map[string]struct {
		from   int
		dedupe bool
	}{
		"begins at a full picture":                   {from: 24, dedupe: true},
		"begins between full pictures":               {from: 29, dedupe: true},
		"begins with the whole programme":            {from: 0, dedupe: true},
		"readers have no reserve, all comes at once": {from: 24},
	} {
		t.Run(name, func(t *testing.T) {
			sp := newTSSplicer()
			now := time.Unix(1000, 0)
			sp.arrive(now)
			out, _ := sp.feed(showing(0, 100, 900000, false), nil, 0)
			for again := range 3 { // each connection is replaced in turn
				sp.reconnect(tc.dedupe)
				now = now.Add(10 * time.Second)
				sp.arrive(now)
				from := tc.from + 100*again
				out, _ = sp.feed(showing(from, 200+100*again, 5000*int64(again+1), false), out, int64(len(out)))
				if !sp.joinedOnce(t).continued {
					t.Fatal("the new connection doesn't go on from the last picture")
				}
			}
			shown := shownPictures(t, out)
			if len(shown) < 390 {
				t.Fatalf("%d pictures shown", len(shown))
			}
			for i, n := range shown {
				if n != i {
					t.Fatalf("picture %d comes where %d belongs", n, i)
				}
			}
		})
	}
}

func (s *tsSplicer) joinedOnce(t *testing.T) *tsJoin {
	t.Helper()
	j := s.joined
	if s.joined = nil; j == nil {
		t.Fatal("the new connection was not entered")
	}
	return j
}

// What a new connection brings that was not shown before is entered at its first full
// picture, as ever.
func TestTSSpliceEntersNewPicturesAtOnce(t *testing.T) {
	for _, from := range []int{240, 245} {
		sp := newTSSplicer()
		out, _ := sp.feed(showing(0, 100, 900000, false), nil, 0)
		sp.reconnect(true)
		out, _ = sp.feed(showing(from, 300, 5000, false), out, int64(len(out)))
		if j := sp.joinedOnce(t); j.continued || j.resent != 0 {
			t.Fatalf("new pictures taken for old ones: %+v", j)
		}
		shown := shownPictures(t, out)
		if want := (from + 11) / 12 * 12; shown[99] != want {
			t.Fatalf("after picture %d comes %d, want %d", shown[98], shown[99], want)
		}
	}
}

// A connection may begin further back than the one before it did.
func TestTSSpliceFindsTheKnownBehindOlderPictures(t *testing.T) {
	sp := newTSSplicer()
	now := time.Unix(1000, 0)
	sp.arrive(now)
	out, _ := sp.feed(showing(120, 200, 900000, false), nil, 0)
	sp.reconnect(true)
	stream := showing(0, 300, 5000, false)
	for len(stream) > 0 {
		now = now.Add(5 * time.Millisecond)
		sp.arrive(now)
		n := min(len(stream), 5*tsPacket*7+11)
		var more []byte
		more, _ = sp.feed(stream[:n], nil, int64(len(out)))
		out, stream = append(out, more...), stream[n:]
	}
	if !sp.joinedOnce(t).continued {
		t.Fatal("the new connection doesn't go on from the last picture")
	}
	for i, n := range shownPictures(t, out) {
		if n != 120+i {
			t.Fatalf("picture %d comes where %d belongs", n, 120+i)
		}
	}
}

// A still image looks the same for ever. It must not keep a new connection out.
func TestTSSpliceStillImageGoesOn(t *testing.T) {
	sp := newTSSplicer()
	out, _ := sp.feed(showing(0, 100, 900000, true), nil, 0)
	before := len(out)
	sp.reconnect(true)
	out, _ = sp.feed(showing(0, 60, 5000, true), out, int64(len(out)))
	if got := (len(out) - before) / tsPacket / 4; got < 58 {
		t.Fatalf("only %d of 60 pictures of a still image went on", got)
	}
	shownPictures(t, out)
}

// Readers without a reserve don't wait for old pictures that come no faster than they play.
func TestTSSpliceStarvedReadersDontWait(t *testing.T) {
	sp := newTSSplicer()
	now := time.Unix(1000, 0)
	sp.arrive(now)
	out, _ := sp.feed(showing(0, 300, 900000, false), nil, 0)
	before := len(out)
	sp.reconnect(false)
	stream, step := showing(0, 300, 5000, false), 4*tsPacket
	for i := 0; i < len(stream); i += step {
		now = now.Add(40 * time.Millisecond)
		sp.arrive(now)
		out, _ = sp.feed(stream[i:min(i+step, len(stream))], out, int64(len(out)))
		if len(out) > before {
			if played := now.Sub(time.Unix(1000, 0)); played > 3*time.Second {
				t.Fatalf("starved readers waited %v", played)
			}
			return
		}
	}
	t.Fatal("starved readers got nothing")
}
