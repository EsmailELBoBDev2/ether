package livetv

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// The stand-in source sends nothing for a while and then that much picture at once, in
// pieces of two seconds. Source piece i is there at sourceAt(i).
func (e *burstSource) sourceAt(i int) time.Time {
	return e.start.Add(time.Duration(i/e.burst*e.burst) * 2 * time.Second)
}

// burstSource is the copy of that source and the encoder that takes over from it. The
// pieces of both are named after the source piece they hold.
type burstSource struct {
	decisionTranscoder
	g       *inputGrant
	start   time.Time
	burst   int // pieces that come at once
	damaged map[int]bool
	warmUp  time.Duration // until the encoder has its first piece; 0 it never has one
	pace    time.Duration // the least between two pieces of the encoder; 0 is none
	broken  bool          // the encoder's list can't be had

	mu         sync.Mutex
	torn       int64
	encoders   []*burstPieces
	copyClosed time.Time
	decision   core.Decision
	joinedAt   *pieceStart
}

type burstPieces struct {
	core.HLSSession
	src     *burstSource
	encoder bool
	first   int // the source piece the encoder begins with
	started time.Time
	listed  time.Time // when the first list with a piece went out
	closed  time.Time
}

func (e *burstSource) StartHLS(_ context.Context, req core.HLSRequest) (core.HLSSession, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if req.Decision.VideoCopy {
		return &burstPieces{src: e, started: time.Now()}, nil
	}
	first := 0
	for !e.sourceAt(first).After(time.Now()) {
		first++
	}
	p := &burstPieces{src: e, encoder: true, first: first, started: time.Now()}
	e.encoders = append(e.encoders, p)
	e.decision, e.joinedAt = req.Decision, e.g.joinAt.Swap(nil)
	return p, nil
}

func (p *burstPieces) Close() error {
	p.src.mu.Lock()
	defer p.src.mu.Unlock()
	if p.encoder {
		if p.closed.IsZero() {
			p.closed = time.Now()
		}
	} else if p.src.copyClosed.IsZero() {
		p.src.copyClosed = time.Now()
	}
	return nil
}

func (p *burstPieces) ServePlaylist(w http.ResponseWriter, _ *http.Request) {
	p.src.mu.Lock()
	defer p.src.mu.Unlock()
	if p.encoder && p.src.broken {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n")
	for i := 0; ; i++ {
		at := p.src.sourceAt(p.first + i)
		if p.encoder {
			if p.src.warmUp == 0 {
				return
			}
			at = later(at.Add(500*time.Millisecond), p.started.Add(p.src.warmUp+time.Duration(i)*p.src.pace))
		}
		if at.After(time.Now()) {
			return
		}
		if p.encoder && p.listed.IsZero() {
			p.listed = time.Now()
		}
		fmt.Fprintf(w, "#EXTINF:2.000,\n%05d.ts\n", i)
	}
}

func (p *burstPieces) ServeSegment(w http.ResponseWriter, _ *http.Request, n int) {
	name := "cut"
	if p.encoder {
		name = "conv"
	} else if p.src.damaged[n] {
		// Packets of this piece's picture are missing in the input.
		p.src.mu.Lock()
		p.src.torn++
		p.src.g.snap.Store(&healthSnap{h: UpstreamHealth{Kind: "ts", Connected: true, LiveSocket: true, torn: p.src.torn}})
		p.src.mu.Unlock()
	}
	fmt.Fprintf(w, "%s-%d", name, p.first+n)
}

// burstTap is the input's store with a full picture every two seconds and the copy
// reading it, so the producer can tell where the piece after the copied ones begins.
func burstTap(g *inputGrant) {
	const second = 25
	gen := &tsGen{cc: map[int]byte{}, gop: 1 << 30, dts: 900000}
	tap, feed := keyStartTap()
	tap.ring = make([]byte, 1<<22)
	for f := range 120 * second {
		gen.frame = 1
		if f%(2*second) == 0 {
			gen.frame = 0
		}
		feed(gen.next())
	}
	g.tap = tap
	tap.mu.Lock()
	defer tap.mu.Unlock()
	for _, m := range tap.marks {
		if m.key {
			copied := tap.addReaderLocked(g, m.entry)
			copied.off = tap.written
			return
		}
	}
}

// A copied channel whose picture stays damaged is converted. The copy goes on until the
// encoder has caught up with it, and no piece is lost or comes twice, which is what a
// recording of the channel keeps. An encoder that fails or does not catch up leaves the
// channel a copy, and is not tried again and again.
func TestADamagedCopyPlaysOnUntilTheEncoderHasCaughtUp(t *testing.T) {
	for _, tc := range []struct {
		name      string
		burst     int
		warmUp    time.Duration
		pace      time.Duration
		within    time.Duration // the latest the copy may end after the encoder's start
		broken    bool
		dies      bool
		converted bool
	}{
		{name: "ten seconds at once", burst: 5, warmUp: 3300 * time.Millisecond, converted: true},
		{name: "a source without gaps", burst: 1, warmUp: 3300 * time.Millisecond, within: 6 * time.Second, converted: true},
		{name: "the encoder is slower than the channel", burst: 1, warmUp: 3300 * time.Millisecond, pace: 3300 * time.Millisecond},
		{name: "the encoder never has a piece", burst: 5},
		{name: "the encoder fails", burst: 5, warmUp: time.Second, broken: true},
		{name: "the source dies while the encoder starts", burst: 5, dies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				g := &inputGrant{ctx: ctx, cancel: func() {}, reserve: 12 * time.Second}
				src := &burstSource{g: g, start: time.Now(), burst: tc.burst, warmUp: tc.warmUp, pace: tc.pace, broken: tc.broken,
					damaged: map[int]bool{10: true, 11: true, 12: true, 40: true, 41: true, 42: true}}
				var log lockedBuffer
				s := &Service{ctx: ctx, o: Options{Logger: slog.New(slog.NewTextHandler(&log, nil)), Now: time.Now}}
				s.setTranscoder(src)
				ss := &session{ctx: ctx, ready: true, info: SessionInfo{ID: "damaged", Channel: Channel{ID: directChannelPrefix + "1", Kind: "iptv"}}}
				g.snap.Store(&healthSnap{h: UpstreamHealth{Kind: "ts", Connected: true, LiveSocket: true}})
				s.inputRelay.health.Store(ss, g)
				g.resources = map[string]*relayResource{"0": {name: "input.ts"}}
				s.inputRelay.bySess = map[*session]*inputGrant{ss: g}
				info := core.MediaInfo{Container: "mpegts", Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1920, Height: 1080}, {Type: "audio", Codec: "ac3"}}}
				dec := core.Decision{Container: transcode.ContainerMPEGTS, VideoCopy: true, AudioCopy: true}
				p := s.newRelayProducer(ss, info, ss.caps, dec, 2*time.Second)
				p.tl.slates = func(slateProfile) *slateClip {
					return &slateClip{ext: "ts", dur: 2 * time.Second, data: slateTS(0)}
				}
				copying := &burstPieces{src: src, started: time.Now()}
				if err := p.adopt("copied", copying, func() {}, info, dec, 2*time.Second, true); err != nil {
					t.Fatal(err)
				}
				burstTap(g)
				lease := s.runRelay(ss, p)
				defer lease.release()

				// What a recording of the channel gets: every piece, as it comes.
				got := map[int64]string{}
				collect := func() {
					p.tl.mu.Lock()
					defer p.tl.mu.Unlock()
					for _, seg := range slices.Concat(p.tl.history, p.tl.window) {
						if !seg.slate && len(seg.data) > 0 {
							got[seg.seq] = string(seg.data)
						}
					}
				}
				if tc.dies {
					time.Sleep(23 * time.Second)
					g.snap.Store(&healthSnap{h: UpstreamHealth{Kind: "ts", Failed: true, Stalled: true, DataAge: 5 * time.Second}})
					time.Sleep(3 * time.Second)
					src.mu.Lock()
					defer src.mu.Unlock()
					if len(src.encoders) == 0 || src.encoders[0].closed.IsZero() {
						t.Errorf("the encoder of the dead input still runs:\n%s", log.String())
					}
					if !strings.Contains(log.String(), `reason="input failed"`) {
						t.Errorf("the channel did not go on to another input:\n%s", log.String())
					}
					return
				}
				for until := src.start.Add(75 * time.Second); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
					collect()
				}
				var pieces []string
				seqs := make([]int64, 0, len(got))
				for seq := range got {
					seqs = append(seqs, seq)
				}
				slices.Sort(seqs)
				for _, seq := range seqs {
					pieces = append(pieces, got[seq])
				}

				next := 0
				for _, piece := range pieces {
					_, n, _ := strings.Cut(piece, "-")
					i, err := strconv.Atoi(n)
					if err != nil || i != next {
						t.Errorf("after source piece %d came %q: %v", next-1, piece, pieces)
						break
					}
					next++
				}
				if next < 30 {
					t.Errorf("only %d pieces reached the recording", next)
				}
				src.mu.Lock()
				defer src.mu.Unlock()
				if len(src.encoders) != 1 {
					t.Fatalf("%d encoders were started, want one", len(src.encoders))
				}
				enc := src.encoders[0]
				p.mu.Lock()
				escalated, asked := p.escalated, p.steadyBusy || p.steady != nil || !p.steadyRetryAt.IsZero()
				p.mu.Unlock()
				if asked {
					t.Error("Steady was asked as well")
				}
				if !src.decision.AudioCopy || src.decision.Container != transcode.ContainerMPEGTS {
					t.Errorf("the encoder changes what the player gets: %+v", src.decision)
				}
				if src.joinedAt == nil {
					t.Error("the encoder was not told to begin with the next piece")
				}
				if escalated != tc.converted {
					t.Errorf("converted %t, want %t", escalated, tc.converted)
				}
				if !tc.converted {
					if !src.copyClosed.IsZero() {
						t.Errorf("the copy was ended after %s", src.copyClosed.Sub(src.start))
					}
					if enc.closed.IsZero() || enc.closed.Sub(enc.started) > 31*time.Second {
						t.Errorf("the encoder was given up after %s", enc.closed.Sub(enc.started))
					}
					return
				}
				if src.copyClosed.IsZero() || enc.listed.IsZero() || src.copyClosed.Before(enc.listed) {
					t.Errorf("the copy was ended at %s, the encoder's first piece came at %s", src.copyClosed.Sub(src.start), enc.listed.Sub(src.start))
				}
				if took := src.copyClosed.Sub(enc.started); tc.within > 0 && took > tc.within {
					t.Errorf("the change came %s after the encoder's start", took)
				}
				if !strings.HasPrefix(pieces[len(pieces)-1], "conv-") {
					t.Errorf("the recording ends with %s", pieces[len(pieces)-1])
				}
			})
		})
	}
}
