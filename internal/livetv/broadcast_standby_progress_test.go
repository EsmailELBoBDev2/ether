package livetv

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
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

func (x *standbyTransport) supply(t *testing.T, n int) {
	var data []byte
	for range n {
		data = append(data, x.gen.next()...)
	}
	if err := x.tap.fillTS(bytes.NewReader(data)); err != io.EOF {
		t.Fatal(err)
	}
}

func (x *standbyTransport) send(t *testing.T, n int) {
	x.supply(t, n)
	x.consume(t, x.tap.written)
}

func (x *standbyTransport) consume(t *testing.T, end int64) int64 {
	t.Helper()
	start := x.reader.off
	var buf [tsPacket * 128]byte
	for x.reader.off < end {
		n, _, err := x.tap.readAs(t.Context(), x.reader, x.reader.off, buf[:min(int64(len(buf)), end-x.reader.off)])
		if err != nil || n == 0 {
			t.Fatalf("tap read %d: %v", n, err)
		}
	}
	x.tap.mu.Lock()
	x.tap.publishLocked()
	x.tap.mu.Unlock()
	return x.tap.picturesLocked(start, x.reader.off)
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
	// Stop the service before sharing the fixture with a virtual clock.
	// Its background database work must stay outside the test bubble.
	owner := testService(t, Options{})
	if _, err := owner.ImportSource(t.Context(), Source{ID: "account", Name: "Local", Playlist: "#EXTM3U\n#EXTINF:-1,Local\nhttp://provider.test/primary.ts\n"}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"healthy", "silent", "failed", "slow", "all silent", "all failed", "recording", "recovered", "no backup", "sole slow", "burst2", "burst4", "burst6", "503", "half rate", "two fps", "no picture", "sound stopped"} {
		t.Run(kind, func(t *testing.T) {
			burst := map[string]int{"burst2": 2, "burst4": 4, "burst6": 6}[kind]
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
				if burst != 0 {
					x.send(t, 25*burst)
				} else {
					for range 4 {
						x.send(t, 150)
						time.Sleep(6 * time.Second)
					}
					x.send(t, 150)
					h, _ := s.inputHealth(ss)
					if h.pictureThreshold() < tapStallMax {
						t.Fatalf("burst limit %v", h.pictureThreshold())
					}
				}
				start := time.Now()
				dec := &providerBroadcastDecoder{}
				dec.decodedAt.Store(start.UnixNano())
				if kind == "no picture" {
					dec.decodedAt.Store(0)
				}
				asks := map[string]int{}
				var switched time.Duration
				var chosen string
				p := &providerBroadcastPlanner{s: s, channel: Channel{ID: "channel", StreamSources: []StreamSource{primary, a, b}}, ladder: newSteadyLadder(), format: transcode.RawFormat{Width: 640, Height: 360, FPSNum: 25, FPSDen: 1, Channels: 2, SampleRate: 48000, PixelFormat: "yuv420p"}, attempt: &steadyAttempt{src: primary, link: &steadyLink{ss: ss}, decoder: dec}}
				if kind == "recording" || burst != 0 || kind == "503" || kind == "recovered" {
					s.o.DB = owner.o.DB
					p.channel.SourceID = "account"
					for i := range p.channel.StreamSources {
						p.channel.StreamSources[i].AuthSourceID = "account"
					}
					s.setSourceEntry("account", authEntry{limit: 2, at: time.Now()})
					for _, key := range []string{"primary", "recording"} {
						if kind != "recording" && key == "recording" {
							continue
						}
						release, err := s.acquireProviderInput(ctx, "account", key, 2)
						if err != nil {
							t.Fatal(err)
						}
						defer release()
					}
				}
				if kind == "503" {
					p.channel.StreamSources[2].AuthSourceID = ""
					p.channel.SourceID = ""
					s.o.HTTPClient = &http.Client{Transport: lifecycleTransport(func(r *http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
					})}
				}
				if kind == "two fps" {
					dec.frame = time.Second / 2
				}
				if kind == "no backup" {
					p.channel.StreamSources = p.channel.StreamSources[:1]
				}
				if kind == "sole slow" {
					p.channel.StreamSources = p.channel.StreamSources[:2]
				}
				p.retry = func() { switched = time.Since(start); chosen = p.ladder.next }
				p.runner = &broadcastFakeRunner{decoder: func(_ context.Context, req transcode.DecoderRequest) (transcode.Decoder, error) {
					if req.Format != p.format {
						t.Error("changed output format")
					}
					var grant *inputGrant
					id := ""
					s.inputRelay.mu.Lock()
					for link := range s.inputRelay.bySess {
						if link.info.ID == req.SessionID {
							id = link.inputSource.ID
							grant = s.inputRelay.bySess[link]
						}
					}
					s.inputRelay.mu.Unlock()
					asks[id]++
					t.Logf("opening %q at %v", id, time.Since(start))
					d := &standbyFirstFrame{}
					if id == "a" || kind == "all silent" || kind == "all failed" {
						switch kind {
						case "503":
							fetch, stop := context.WithCancel(ctx)
							defer stop()
							grant.admitting.Store(true)
							res, _ := s.fetchRelayUpstream(fetch, stop, grant, a.URL, &http.Request{}, false)
							if res != nil {
								res.Body.Close()
							}
							if !s.inputRelay.door.full("channel", "a", start) {
								t.Error("503 did not reach opening door")
							}
							d.closed = true
						case "sole slow":
							d.delay = 6 * time.Second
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
				if burst != 0 {
					for tick := 1; tick <= 60*25; tick++ {
						time.Sleep(40 * time.Millisecond)
						dec.decodedAt.Store(time.Now().UnixNano())
						if tick%(25*burst) == 0 {
							x.send(t, 25*burst)
						}
						if tick == 45 {
							synctest.Wait()
							used := s.inputRelay.taps.inUse("account")
							err := s.withProviderCapacity(context.WithValue(ctx, providerWaitKey{}, time.Time{}), Channel{ID: "other", SourceID: "account"}, StreamSource{AuthSourceID: "account"}, func(ctx context.Context) error {
								release, err := s.acquireProviderInput(ctx, "account", "other", 2)
								if err == nil {
									release()
								}
								return err
							})
							t.Logf("at 1.8s occupied=%d, new viewer=%v", used, err)
							if err != nil {
								t.Error("standby kept the viewer slot")
							}
						}
					}
					synctest.Wait()
					if chosen != "" || len(asks) != 0 {
						t.Errorf("startup burst %ds: switched %q, extra opens %v", burst, chosen, asks)
					}
					return
				}
				if kind == "sound stopped" {
					for range 100 {
						x.send(t, 1)
						time.Sleep(40 * time.Millisecond)
					}
				} else if kind == "half rate" {
					for range 250 {
						time.Sleep(80 * time.Millisecond)
						x.send(t, 1)
						dec.decodedAt.Store(time.Now().UnixNano())
					}
				} else if kind == "two fps" {
					for i := 1; i <= 1200; i++ {
						time.Sleep(500 * time.Millisecond)
						dec.decodedAt.Store(time.Now().UnixNano())
						if i%12 == 0 {
							x.send(t, 150)
						}
					}
					synctest.Wait()
					if len(asks) != 0 || chosen != "" {
						t.Errorf("called backup on 2 fps input: %v", asks)
					}
					return
				} else if kind == "recovered" {
					time.Sleep(2 * time.Second)
					for i := range 65 {
						dec.decodedAt.Store(time.Now().UnixNano())
						x.send(t, 5)
						time.Sleep(200 * time.Millisecond)
						if i == 1 {
							synctest.Wait()
							release, err := s.acquireProviderInput(ctx, "account", "viewer", 2)
							if err != nil {
								t.Error("recovered primary did not return standby place")
							} else {
								release()
							}
						}
					}
				} else {
					time.Sleep(20 * time.Second)
				}
				synctest.Wait()
				t.Logf("switched %q at %v, asks %v", chosen, switched, asks)
				if kind != "no picture" && chosen == "" && strings.Count(log.String(), "live input kept") != 1 {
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
				case "no picture":
					if asks["a"] != 1 {
						t.Errorf("no picture and no data: %v", asks)
					}
				case "sound stopped":
					if chosen != "a" {
						t.Error("unpaired video blocked standby")
					}
				case "recovered":
					if p.standby != nil {
						t.Error("recovered input kept backup open")
					}
					if chosen != "" || asks["a"] != 1 || asks["b"] != 0 {
						t.Errorf("primary recovered: %v", asks)
					}
				case "sole slow":
					if chosen != "a" || asks["a"] != 1 || switched > 8*time.Second {
						t.Error("sole backup lost its first picture")
					}
				case "healthy":
					if chosen != "a" || switched > 3*time.Second {
						t.Errorf("waited %v despite empty reserve", switched)
					}
				case "slow":
					if chosen != "a" || asks["b"] != 0 {
						t.Error("good standby lost its three seconds")
					}
				case "half rate":
					if chosen != "a" {
						t.Error("half speed with empty reserve stayed on primary")
					}
				case "503", "failed", "silent":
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
			x.supply(t, 100)
			dec := &providerBroadcastDecoder{}
			var delivered int64
			for range 600 / seconds {
				x.supply(t, 25*seconds)
				for range 25 * seconds {
					end := x.reader.off
					for end < x.tap.written && x.tap.picturesLocked(x.reader.off, end) == 0 {
						end += tsPacket
					}
					n := x.consume(t, end)
					if n > 0 {
						dec.decodedAt.Store(time.Now().UnixNano())
						delivered += n
					}
					time.Sleep(40 * time.Millisecond)
					h, ok := s.inputHealth(ss)
					if !ok || h.ReserveDepth < standbyReserveFloor {
						t.Fatalf("batch %ds, reserve %s", seconds, h.ReserveDepth)
					}
					if stressed, _ := standbyStress(h, ok, dec.sinceDecoded(time.Now())); stressed {
						t.Fatalf("called a backup in a covered %ds burst", seconds)
					}
				}
			}
			if delivered != 15000 {
				t.Errorf("read %d pictures", delivered)
			}
			if x.tap.stallAfter < time.Duration(seconds)*time.Second {
				t.Errorf("did not learn %ds bursts: %s", seconds, x.tap.stallAfter)
			}
		})
	}
}
