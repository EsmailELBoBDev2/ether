package livetv

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// stepRunner counts live encoders against a hard limit, as a graphics card does.
type stepRunner struct {
	mu         sync.Mutex
	limit      int
	live, peak int
	encoders   []*stepEncoder
	tag        any
	origin     time.Time
	refuse     bool // optional steps
	fail       bool // every change
}

type stepIndex struct {
	mu sync.Mutex
	stagedIndex
}

func (i *stepIndex) Latest() (transcode.Segment, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stagedIndex.Latest()
}
func (i *stepIndex) Window(from, until time.Time) []transcode.Segment {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stagedIndex.Window(from, until)
}
func (i *stepIndex) Since(seq int64, n int) []transcode.Segment {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stagedIndex.Since(seq, n)
}
func (i *stepIndex) Generation(id uint64) (transcode.GenerationFormat, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.stagedIndex.Generation(id)
}

type stepEncoder struct {
	costEncoder
	runner *stepRunner
	media  *stepIndex
	req    transcode.EncoderRequest
	once   sync.Once
	speed  float64
}

func (r *stepRunner) StartDecoder(context.Context, transcode.DecoderRequest) (transcode.Decoder, error) {
	return nil, core.ErrNotAvailable
}
func (r *stepRunner) StartEncoder(_ context.Context, req transcode.EncoderRequest) (transcode.ContinuousEncoder, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live >= r.limit {
		return nil, transcode.ErrTooManyTranscodes
	}
	r.live++
	r.peak = max(r.peak, r.live)
	index := &stepIndex{}
	index.name = req.SessionID
	id := index.run(r.tag, req.StartSeq, r.origin.Add(time.Duration(req.StartSeq)*2*time.Second), 3, req.Decision.MaxHeight)
	format := index.formats[id]
	format.Bandwidth = req.Decision.BitrateKbps * 1000
	index.formats[id] = format
	e := &stepEncoder{costEncoder: costEncoder{index: index}, runner: r, media: index, req: req, speed: 1}
	r.encoders = append(r.encoders, e)
	return e, nil
}
func (e *stepEncoder) Write(ctx context.Context, _ transcode.RawFrame) error { return ctx.Err() }
func (e *stepEncoder) RealtimeSpeed() float64 {
	e.runner.mu.Lock()
	defer e.runner.mu.Unlock()
	return e.speed
}
func (e *stepEncoder) Close() error {
	e.once.Do(func() {
		e.runner.mu.Lock()
		e.runner.live--
		e.runner.mu.Unlock()
		e.media.mu.Lock()
		e.media.ended = true
		e.media.mu.Unlock()
	})
	return nil
}
func (e *stepEncoder) Retune(to, _ transcode.RetuneStep) <-chan transcode.RetuneResult {
	done := make(chan transcode.RetuneResult, 1)
	e.runner.mu.Lock()
	defer e.runner.mu.Unlock()
	if e.runner.fail || e.runner.refuse && to.Work.Kind == transcode.ChannelWorkOptional {
		done <- transcode.RetuneResult{Err: transcode.ErrNoChannelCapacity}
		return done
	}
	e.media.mu.Lock()
	defer e.media.mu.Unlock()
	last, _ := e.media.stagedIndex.Latest()
	e.media.run(e.runner.tag, last.Seq+1, last.Start.Add(last.Duration), 3, e.req.Decision.MaxHeight)
	last, _ = e.media.stagedIndex.Latest()
	format := e.media.formats[last.Generation]
	format.Bandwidth = to.BitrateKbps * 1000
	e.media.formats[last.Generation] = format
	done <- transcode.RetuneResult{Seq: last.Seq - 2}
	return done
}

type stepChannel struct {
	*stagedChannel
	runner *stepRunner
	reg    broadcastRegistry
}

// newStepChannel is a channel whose better picture is 1080p at 8000 kbps and
// whose baseline is 720p at 3000, as on a host without a graphics card.
func newStepChannel(t *testing.T, limit int) *stepChannel {
	h := &stepChannel{stagedChannel: newStagedChannel(t)}
	h.runner = &stepRunner{limit: limit, tag: h.tag, origin: h.now}
	b := h.b
	b.runner, b.logger = h.runner, slog.New(slog.DiscardHandler)
	b.format = transcode.RawFormat{Width: 1920, Height: 1080, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: "yuv420p"}
	b.picture = libraryPicture{height: 1080, kbps: 8000, upgraded: true}
	b.ladder = b.picture.ladder()
	h.reg.outputs = map[broadcastKey]*broadcast{{channelID: h.c.ID}: b}
	return h
}

// tune attaches a viewer limited to kbps (0 for no limit), as startBroadcastAttempt does.
func (h *stepChannel) tune(ctx context.Context, name string, kbps int) (*session, error) {
	caps := fmp4Caps
	caps.MaxBitrateKbps = kbps
	step := h.b.ladder.step(caps)
	lease, err := h.reg.acquire(ctx, broadcastKey{channelID: h.c.ID}, fmt.Sprintf("%d-%d", step.height, step.kbps), core.Decision{VideoCodec: "h264", MaxHeight: step.height, BitrateKbps: step.kbps},
		func() (*broadcast, error) { return nil, errors.New("the channel is already running") }, caps)
	if err != nil {
		return nil, err
	}
	return &session{ctx: ctx, user: core.User{ID: 1, IsOwner: true}, ready: true, caps: caps, info: SessionInfo{ID: name, UserID: 1, Channel: h.c}, broadcast: lease}, nil
}

// running lists the pictures being encoded, highest bitrate first.
func (h *stepChannel) running() string {
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	var rates []int
	for _, r := range h.b.renditions {
		rates = append(rates, r.now.kbps)
	}
	slices.Sort(rates)
	slices.Reverse(rates)
	return strings.Trim(fmt.Sprint(rates), "[]")
}

func (h *stepChannel) watching(ss *session) int {
	ss.broadcast.mu.Lock()
	defer ss.broadcast.mu.Unlock()
	h.b.mu.Lock()
	defer h.b.mu.Unlock()
	return ss.broadcast.attached.now.kbps
}

func (h *stepChannel) playlist(t *testing.T, ss *session) string {
	t.Helper()
	code, body := get(func(w http.ResponseWriter, r *http.Request) { h.s.serveBroadcastPlaylist(w, r, ss) })
	if code != http.StatusOK {
		t.Fatalf("playlist: %d %s", code, body)
	}
	return body
}

// runs lists what a viewer is sent, one height and bitrate for each encoder run.
func (h *stepChannel) runs(t *testing.T, ss *session) (out []pictureStep) {
	t.Helper()
	h.playlist(t, ss)
	ss.delivery.mu.Lock()
	defer ss.delivery.mu.Unlock()
	for _, span := range ss.delivery.spans {
		_, _, height, bandwidth := span.format()
		out = append(out, pictureStep{height: height, kbps: bandwidth / 1000})
	}
	return out
}

func (h *stepChannel) stop() {
	h.b.close()
}

// The lab's four viewers use at most three encoders in every order, and two when
// there are only two. No limit is exceeded and
// nobody's picture changes size.
func TestViewersShareAFewPictures(t *testing.T) {
	orders := [][]int{}
	var permute func(done, rest []int)
	permute = func(done, rest []int) {
		if len(rest) == 0 {
			orders = append(orders, slices.Clone(done))
		}
		for i := range rest {
			permute(append(slices.Clone(done), rest[i]), slices.Delete(slices.Clone(rest), i, i+1))
		}
	}
	permute(nil, []int{0, 3000, 2500, 2000})
	for limit := 1; limit <= 4; limit++ {
		t.Run(fmt.Sprint("limit=", limit), func(t *testing.T) {
			for _, order := range orders {
				synctest.Test(t, func(t *testing.T) {
					h := newStepChannel(t, limit)
					defer h.stop()
					sessions := map[int]*session{}
					for _, kbps := range order {
						ss, err := h.tune(t.Context(), fmt.Sprint(kbps), kbps)
						if limit == 1 && order[0] == 0 && kbps > 0 && kbps < 3000 {
							// Beta 9 refuses a second picture too.
							if !errors.Is(err, transcode.ErrTooManyTranscodes) {
								t.Fatalf("order %v: %d: %v", order, kbps, err)
							}
							continue
						}
						if err != nil {
							t.Fatalf("order %v: %d was refused: %v", order, kbps, err)
						}
						sessions[kbps] = ss
					}
					synctest.Wait()
					h.runner.mu.Lock()
					peak := h.runner.peak
					h.runner.mu.Unlock()
					want := map[bool]string{false: "8000 2000", true: "8000 3000 2000"}[limit > 2]
					if peak != min(limit, 3) || limit > 1 && h.running() != want {
						t.Fatalf("order %v: peak %d, running %s", order, peak, h.running())
					}
					for kbps, ss := range sessions {
						sent := h.runs(t, ss)
						for _, run := range sent {
							if kbps > 0 && run.kbps > kbps || run.height != sent[0].height {
								t.Fatalf("order %v: limit %d was sent %+v", order, kbps, sent)
							}
						}
					}
					h.b.mu.Lock()
					viewers, attached := h.b.viewers, 0
					for _, r := range h.b.renditions {
						attached += r.viewers
					}
					h.b.mu.Unlock()
					if viewers != len(sessions) || attached != len(sessions) {
						t.Fatalf("order %v: viewers=%d, on encoders=%d", order, viewers, attached)
					}
					for _, ss := range sessions {
						ss.broadcast.close()
						ss.delivery.close()
					}
				})
			}
		})
	}
}

// With one encoder, a viewer limited to 3000 has the full picture lowered to
// that. It goes back up once they have an encoder of their own, at the size they
// already watch, and stops with them.
func TestFullPictureIsLoweredOnlyWhileAViewerNeedsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newStepChannel(t, 1)
		defer h.stop()
		full, err := h.tune(t.Context(), "full", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := h.runs(t, full); len(got) != 1 || got[0].kbps != 8000 {
			t.Fatalf("started at %+v", got)
		}
		limited, err := h.tune(t.Context(), "limited", 3000)
		if err != nil {
			t.Fatal(err)
		}
		if got := h.runs(t, limited); len(got) != 1 || got[0].kbps != 3000 {
			t.Fatalf("the limited viewer was sent %+v", got)
		}
		if body := h.playlist(t, limited); strings.Contains(body, "DISCONTINUITY") {
			t.Fatalf("the limited viewer's playlist starts before their picture:\n%s", body)
		}
		time.Sleep(5 * time.Minute)
		if h.running() != "3000" {
			t.Fatalf("running %s while a limited viewer shares it", h.running())
		}
		h.runner.mu.Lock()
		h.runner.limit = 2
		h.runner.mu.Unlock()
		time.Sleep(6 * time.Second)
		if h.runs(t, limited); h.watching(limited) != 3000 {
			t.Fatal("the limited viewer left their limit")
		}
		time.Sleep(6 * time.Second)
		if h.running() != "8000 3000" {
			t.Fatalf("running %s after an encoder came free", h.running())
		}
		for _, ss := range []*session{full, limited} {
			for _, run := range h.runs(t, ss) {
				if run.height != 1080 {
					t.Fatalf("%s changed size: %+v", ss.info.ID, h.runs(t, ss))
				}
			}
		}
		limited.broadcast.close()
		if h.running() != "8000" {
			t.Fatalf("running %s for nobody", h.running())
		}
		full.broadcast.close()
	})
}

// An encoder that falls behind works at a lower bitrate and the same size. A
// return that fails soon after waits twice as long; a refused one changes nothing.
func TestBusyPictureIsLoweredAndBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newStepChannel(t, 1)
		defer h.stop()
		full, err := h.tune(t.Context(), "full", 0)
		if err != nil {
			t.Fatal(err)
		}
		defer full.broadcast.close()
		h.b.mu.Lock()
		r := h.b.renditions["1080-8000"]
		h.b.mu.Unlock()
		busy := func(on bool) { r.queue.mu.Lock(); r.queue.repeating = on; r.queue.mu.Unlock() }
		until := func(kbps string, limit time.Duration) time.Duration {
			t.Helper()
			for start := time.Now(); ; time.Sleep(time.Second) {
				if h.running() == kbps {
					return time.Since(start)
				}
				if time.Since(start) > limit {
					t.Fatalf("still %s after %s, want %s", h.running(), limit, kbps)
				}
			}
		}
		busy(true)
		if d := until("5000", 10*time.Second); d < 5*time.Second {
			t.Fatalf("lowered after %s on a passing dip", d)
		}
		time.Sleep(time.Minute)
		if h.running() != "5000" {
			t.Fatalf("lowered again to %s", h.running())
		}
		busy(false)
		if d := until("8000", 90*time.Second); d < 55*time.Second {
			t.Fatalf("returned after only %s", d)
		}
		busy(true)
		until("5000", 30*time.Second)
		busy(false)
		if d := until("8000", 3*time.Minute); d < 115*time.Second {
			t.Fatalf("a failed return was tried again after %s", d)
		}
		busy(true)
		until("5000", 30*time.Second)
		busy(false)
		h.runner.mu.Lock()
		h.runner.refuse = true
		h.runner.mu.Unlock()
		time.Sleep(15 * time.Minute)
		if h.running() != "5000" {
			t.Fatal("a refused return changed the picture")
		}
		h.runner.mu.Lock()
		h.runner.refuse = false
		h.runner.mu.Unlock()
		until("8000", 6*time.Minute)
		for _, run := range h.runs(t, full) {
			if run.height != 1080 {
				t.Fatalf("the picture changed size: %+v", h.runs(t, full))
			}
		}
	})
}

// A lowering that cannot be made ends the encoder rather than strand a viewer.
func TestLimitedViewerIsServedWhenTheChangeFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newStepChannel(t, 1)
		defer h.stop()
		full, err := h.tune(t.Context(), "full", 0)
		if err != nil {
			t.Fatal(err)
		}
		h.playlist(t, full)
		h.runner.mu.Lock()
		h.runner.fail = true
		h.runner.mu.Unlock()
		limited, err := h.tune(t.Context(), "limited", 3000)
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
		if got := h.runs(t, limited); len(got) != 1 || got[0].kbps > 3000 {
			t.Fatalf("sent %+v", got)
		}
		h.playlist(t, full)
		if h.watching(full) != h.watching(limited) || h.runner.peak != 1 {
			t.Fatalf("full viewer on %d, peak %d", h.watching(full), h.runner.peak)
		}
		full.broadcast.close()
		limited.broadcast.close()
	})
}
