package livetv

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/transcode"
)

// Feed generated transport packets through the real splicer, ring and reader.
// The health snapshot, including the learned limit, comes only from the tap.
type standbyTransport struct {
	tap    *upstreamTap
	reader *tapReader
	gen    tsGen
}

func newStandbyTransport(ctx context.Context, s *Service, ss *session) *standbyTransport {
	g := &inputGrant{ctx: ctx}
	s.inputRelay.health.Store(ss, g)
	rd := &tapReader{g: g}
	tap := &upstreamTap{svc: s, ctx: ctx, body: io.NopCloser(bytes.NewReader(nil)), ts: newTSSplicer(),
		refs: map[*inputGrant]struct{}{g: {}}, active: map[*tapReader]struct{}{rd: {}}, ring: make([]byte, tsPacket*4096), epochStart: time.Now()}
	tap.cond = sync.NewCond(&tap.mu)
	return &standbyTransport{tap, rd, tsGen{cc: map[int]byte{}, gop: 25, dts: tsClockHz}}
}

func (x *standbyTransport) send(t *testing.T, n int) {
	var data []byte
	for range n {
		data = append(data, x.gen.next()...)
	}
	if err := x.tap.fillTS(bytes.NewReader(data)); err != io.EOF {
		t.Fatal(err)
	}
	x.tap.mu.Lock()
	x.reader.off = x.tap.written
	x.tap.publishLocked()
	x.tap.mu.Unlock()
}

func TestStandbyLearnsOnlySuppliedMedia(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Service{ctx: t.Context(), o: Options{Now: time.Now, Logger: slog.New(slog.DiscardHandler)}}
		x := newStandbyTransport(t.Context(), s, &session{})
		x.send(t, 25)
		for range 3 {
			time.Sleep(6 * time.Second)
			x.gen.dts += 6 * tsClockHz
			x.send(t, 1)
			t.Logf("after missing 6s: threshold %v, media clock %d", x.tap.stallAfter, x.tap.ts.clock)
		}
		if x.tap.stallAfter > tapStallAfter {
			t.Fatalf("missing time taught %s", x.tap.stallAfter)
		}
	})
}

type standbyFirstFrame struct {
	standbyTestDecoder
	delay time.Duration
}

func (d *standbyFirstFrame) Next(ctx context.Context) (transcode.RawFrame, error) {
	if d.delay > 0 {
		select {
		case <-ctx.Done():
			return transcode.RawFrame{}, ctx.Err()
		case <-time.After(d.delay):
		}
		d.delay = 0
	}
	return d.standbyTestDecoder.Next(ctx)
}

func TestStandbyProgress(t *testing.T) {
	for _, kind := range []string{"healthy", "silent", "failed", "slow", "all silent", "all failed", "recording", "recovered", "no backup"} {
		t.Run(kind, func(t *testing.T) {
			var owner *Service
			if kind == "recording" {
				owner = testService(t, Options{})
				if _, err := owner.ImportSource(t.Context(), Source{ID: "account", Name: "Local", Playlist: "#EXTM3U\n#EXTINF:-1,Local\nhttp://provider.test/primary.ts\n"}); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				s := &Service{ctx: ctx, o: Options{Now: time.Now, Logger: slog.New(slog.DiscardHandler)}, inputRelay: inputRelay{host: "unused.test", grants: make(map[[32]byte]*inputGrant), bySess: make(map[*session]*inputGrant)}}
				s.history.s = s
				var log bytes.Buffer
				s.o.Logger = slog.New(slog.NewTextHandler(&log, nil))
				primary := StreamSource{ID: "primary", URL: "http://provider.test/primary.ts", Enabled: true}
				a := StreamSource{ID: "a", URL: "http://provider.test/a.m3u8", Enabled: true, Priority: 1}
				b := StreamSource{ID: "b", URL: "http://provider.test/b.ts", Enabled: true, Priority: 2}
				ss := &session{}
				x := newStandbyTransport(ctx, s, ss)
				for range 4 {
					x.send(t, 150)
					time.Sleep(6 * time.Second)
				}
				x.send(t, 150)
				h, _ := s.inputHealth(ss)
				if h.pictureThreshold() < tapStallMax {
					t.Fatalf("burst limit %v", h.pictureThreshold())
				}
				start := time.Now()
				dec := &providerBroadcastDecoder{}
				dec.decodedAt.Store(start.UnixNano())
				asks := map[string]int{}
				var switched time.Duration
				var chosen string
				p := &providerBroadcastPlanner{s: s, channel: Channel{ID: "channel", StreamSources: []StreamSource{primary, a, b}}, ladder: newSteadyLadder(), format: transcode.RawFormat{Width: 640, Height: 360, FPSNum: 25, FPSDen: 1, Channels: 2, SampleRate: 48000, PixelFormat: "yuv420p"}, attempt: &steadyAttempt{src: primary, link: &steadyLink{ss: ss}, decoder: dec}}
				if kind == "recording" {
					s.o.DB = owner.o.DB
					p.channel.SourceID = "account"
					for i := range p.channel.StreamSources {
						p.channel.StreamSources[i].AuthSourceID = "account"
					}
					s.setSourceEntry("account", authEntry{limit: 2, at: time.Now()})
					for _, key := range []string{"primary", "recording"} {
						release, err := s.acquireProviderInput(ctx, "account", key, 2)
						if err != nil {
							t.Fatal(err)
						}
						defer release()
					}
				}
				if kind == "no backup" {
					p.channel.StreamSources = p.channel.StreamSources[:1]
				}
				p.retry = func() { switched = time.Since(start); chosen = p.ladder.next }
				p.runner = &broadcastFakeRunner{decoder: func(_ context.Context, req transcode.DecoderRequest) (transcode.Decoder, error) {
					if req.Format != p.format {
						t.Error("changed output format")
					}
					id := ""
					s.inputRelay.mu.Lock()
					for link := range s.inputRelay.bySess {
						if link.info.ID == req.SessionID {
							id = link.inputSource.ID
						}
					}
					s.inputRelay.mu.Unlock()
					asks[id]++
					t.Logf("opening %q at %v", id, time.Since(start))
					d := &standbyFirstFrame{}
					if id == "a" || kind == "all silent" || kind == "all failed" {
						switch kind {
						case "slow":
							d.delay = 3 * time.Second
						case "silent", "all silent", "recovered":
							d.delay = time.Hour
						case "failed", "all failed":
							d.closed = true
						}
					}
					return d, nil
				}}
				defer func() { cancel(); synctest.Wait(); p.standby.close(s) }()
				go p.watchStandby(ctx)
				if kind == "recovered" {
					time.Sleep(2 * time.Second)
					for range 65 {
						dec.decodedAt.Store(time.Now().UnixNano())
						x.send(t, 5)
						time.Sleep(200 * time.Millisecond)
					}
				} else {
					time.Sleep(15 * time.Second)
				}
				synctest.Wait()
				t.Logf("switched %q at %v, asks %v", chosen, switched, asks)
				if chosen == "" && strings.Count(log.String(), "live input kept") != 1 {
					t.Errorf("expected one explanation: %s", log.String())
				}
				switch kind {
				case "recording", "no backup":
					if kind == "recording" && !strings.Contains(log.String(), "no free connection") {
						t.Errorf("did not reach admission: %s", log.String())
					}
					if len(asks) != 0 || chosen != "" {
						t.Fatalf("unexpected standby: %v", asks)
					}
					if kind == "recording" {
						if release, err := s.acquireProviderInput(ctx, "account", "other", 2); err == nil {
							release()
							t.Fatal("lost an occupied line")
						}
					}
				case "recovered":
					if chosen != "" || asks["a"] != 1 || asks["b"] != 0 {
						t.Errorf("primary recovered: %v", asks)
					}
				case "healthy":
					if chosen != "a" || switched > 3*time.Second {
						t.Errorf("waited %v despite empty reserve", switched)
					}
				case "slow":
					if chosen != "a" || asks["b"] != 0 {
						t.Error("good standby lost its three seconds")
					}
				case "failed", "silent":
					if chosen != "b" || asks["a"] != 1 {
						t.Error("blocked next backup")
					}
				default:
					if chosen != "" || asks["a"] != 1 || asks["b"] != 1 {
						t.Error("repeated or omitted a backup")
					}
				}
			})
		})
	}
}

func TestStandbyCoveredBursts(t *testing.T) {
	for _, seconds := range []int{2, 4, 6} {
		synctest.Test(t, func(t *testing.T) {
			s := &Service{ctx: t.Context(), o: Options{Now: time.Now, Logger: slog.New(slog.DiscardHandler)}}
			ss := &session{}
			x := newStandbyTransport(t.Context(), s, ss)
			x.send(t, 100)
			// A consumer one batch behind, with another four seconds in hand.
			last := int64(0)
			for range 600 / seconds {
				edge := x.tap.written
				x.send(t, 25*seconds)
				x.reader.off = last
				last = edge
				x.tap.publishLocked()
				for range 4 * seconds {
					time.Sleep(250 * time.Millisecond)
					h, ok := s.inputHealth(ss)
					if !ok || h.ReserveDepth < standbyReserveFloor {
						t.Fatalf("batch %ds, reserve %s", seconds, h.ReserveDepth)
					}
					if stressed, _ := standbyStress(h, ok, 40*time.Millisecond); stressed {
						t.Fatalf("called a backup in a covered %ds burst", seconds)
					}
				}
			}
			if x.tap.stallAfter < time.Duration(seconds)*time.Second {
				t.Errorf("did not learn %ds bursts: %s", seconds, x.tap.stallAfter)
			}
		})
	}
}
