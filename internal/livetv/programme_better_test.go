package livetv

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// positionDecoder codes each picture with its source position and its file.
type positionDecoder struct {
	format transcode.RawFormat
	at     time.Duration
	n      int64
	file   byte
	pace   time.Duration
	mu     sync.Mutex
	closed bool
}

func (d *positionDecoder) Next(context.Context) (transcode.RawFrame, error) {
	if d.pace > 0 {
		time.Sleep(d.pace)
	}
	f := blackFrame(d.format, tickSamples(d.format, d.n))
	f.Video[0] = d.file
	f.SourcePTS = d.at + time.Duration(d.n)*time.Second/30
	d.n++
	return f, nil
}

func (d *positionDecoder) Close() error { d.mu.Lock(); d.closed = true; d.mu.Unlock(); return nil }
func (d *positionDecoder) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

type betterPlayback struct {
	fakePlayback
	mu      sync.Mutex
	delay   time.Duration
	length  time.Duration
	release string
	refuse  bool
	caps    []core.ClientCaps
	stopped map[string]int
}

func (b *betterPlayback) PrepareChannel(ctx context.Context, _ *core.User, key core.RatingKey, caps core.ClientCaps, _ string) (*core.PlaySession, error) {
	b.mu.Lock()
	b.caps = append(b.caps, caps)
	b.mu.Unlock()
	select {
	case <-time.After(b.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if b.refuse {
		return nil, core.ErrNotAvailable
	}
	return &core.PlaySession{ID: "best-session", Key: key, Info: core.MediaInfo{Duration: b.length, Streams: []core.StreamInfo{{Type: "video", Codec: "hevc", Width: 3840, Height: 2160}}},
		Resolution: &core.Resolution{Release: core.Release{ID: b.release}}}, nil
}
func (b *betterPlayback) InputURL(id string) string                { return "http://source/" + id }
func (b *betterPlayback) Session(string) (*core.PlaySession, bool) { return nil, false }
func (b *betterPlayback) Stop(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped == nil {
		b.stopped = map[string]int{}
	}
	b.stopped[id]++
}

func TestProgrammeMovesToItsBestCopyAtAnExactPicture(t *testing.T) {
	const length = 2 * time.Hour
	for _, tc := range []struct {
		name     string
		playback *betterPlayback
		title    time.Duration // the channel's title shows this long first
		pace     time.Duration // to decode one picture of the best copy
		from     int           // first picture of the best copy; -1 never, -2 any later one
	}{
		{"ready while the title shows", &betterPlayback{delay: 2 * time.Second, length: length, release: "best"}, 4 * time.Second, 0, 1},
		{"ready on air", &betterPlayback{delay: 10 * time.Second, length: length, release: "best"}, 0, 5 * time.Millisecond, -2},
		{"slow to open but catches up", &betterPlayback{delay: 10 * time.Second, length: length, release: "best"}, 0, 20 * time.Millisecond, -2},
		{"cannot decode fast enough", &betterPlayback{delay: 5 * time.Second, length: length, release: "best"}, 0, 200 * time.Millisecond, -1},
		{"already the best copy", &betterPlayback{length: length, release: "ordinary"}, 0, 0, -1},
		{"another cut of the film", &betterPlayback{length: length + time.Minute, release: "best"}, 0, 0, -1},
		{"does not open", &betterPlayback{refuse: true}, 0, 0, -1},
		{"never finishes opening", &betterPlayback{delay: time.Hour, length: length, release: "best"}, 0, 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := smallBroadcastFormat()
				pb := tc.playback
				var mu sync.Mutex
				var opened []*positionDecoder
				slowOpen := time.Duration(0)
				if tc.name == "slow to open but catches up" {
					slowOpen = 5 * time.Second
				}
				runner := &broadcastFakeRunner{decoder: func(_ context.Context, r transcode.DecoderRequest) (transcode.Decoder, error) {
					time.Sleep(slowOpen)
					mu.Lock()
					defer mu.Unlock()
					opened = append(opened, &positionDecoder{format: f, at: r.Offset, file: 2, pace: tc.pace})
					return opened[len(opened)-1], nil
				}}
				p := &scheduleBroadcastPlanner{s: testService(t, Options{Playback: pb}), channel: testChannel(), format: f, runner: runner, sourceKbps: 3000}
				p.sourceStateLocked("airing").release = "ordinary"
				first := &positionDecoder{format: f, at: 10 * time.Minute, file: 1}
				stopped := 0
				dec, release := p.withBetterCopy(t.Context(), testChannel(), broadcastPlan{id: "airing"}, &programmeSourceResult{decoder: first, release: func() { stopped++ }, releaseID: "ordinary",
					offset: 10 * time.Minute, info: core.MediaInfo{Duration: length}, candidate: Programme{ID: "film", Item: Item{Key: core.MovieKey(1)}}})
				changed := -1
				for n := range 90 * 30 {
					began := time.Now()
					frame, err := dec.Next(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if took := time.Since(began); took > 2*max(tc.pace, time.Millisecond)+time.Second/30 && n > 0 {
						t.Fatalf("the channel waited %s at picture %d", took, n)
					}
					if want := 10*time.Minute + time.Duration(n)*time.Second/30; (frame.SourcePTS - want).Abs() > time.Millisecond {
						t.Fatalf("picture %d shows %s, want %s", n, frame.SourcePTS, want)
					}
					if frame.Video[0] == 2 && changed < 0 {
						changed = n
					} else if frame.Video[0] == 1 && changed >= 0 {
						t.Fatal("went back to the ordinary copy")
					}
					if n == 0 {
						time.Sleep(tc.title) // the input waits, primed, behind the title
					}
					time.Sleep(time.Second / 30)
				}
				if tc.from == -2 && changed < 30 || tc.from != -2 && changed != tc.from {
					t.Fatalf("changed at picture %d, want %d", changed, tc.from)
				}
				state := p.sourceStateLocked("airing").release
				dec.Close()
				release()
				synctest.Wait()
				if want := map[bool]string{true: "best", false: "ordinary"}[changed >= 0]; state != want {
					t.Errorf("a failure on air would exclude %q, want %q", state, want)
				}
				if stopped != 1 || !first.isClosed() || pb.release == "best" && !pb.refuse && pb.delay < time.Hour && pb.stopped["best-session"] == 0 {
					t.Errorf("left open: ordinary stopped %d closed %v, best %v", stopped, first.isClosed(), pb.stopped)
				}
				for i, d := range opened {
					if !d.isClosed() {
						t.Errorf("decoder %d of the best copy left open", i)
					}
				}
				if len(pb.caps) != 1 || !pb.caps[0].BroadcastPreloadSource || pb.caps[0].BroadcastBitrateKbps != 3000 {
					t.Errorf("asked for %+v", pb.caps)
				}
			})
		})
	}
}

// After any failure in an airing, the ordinary copy is left alone.
func TestNoBetterCopyAfterAFailureOrForFixedFiles(t *testing.T) {
	p := &scheduleBroadcastPlanner{s: testService(t, Options{Playback: &betterPlayback{}}), channel: testChannel(), format: smallBroadcastFormat()}
	base := programmeSourceResult{decoder: &positionDecoder{}, release: func() {}, releaseID: "ordinary", info: core.MediaInfo{Duration: 2 * time.Hour}, candidate: Programme{Item: Item{Key: core.MovieKey(1)}}}
	keeps := func(name string, change func(*programmeSourceResult)) {
		t.Helper()
		r := base
		change(&r)
		if d, _ := p.withBetterCopy(t.Context(), testChannel(), broadcastPlan{id: name}, &r); d != r.decoder {
			d.Close()
			t.Errorf("%s: looked for a better copy", name)
		}
	}
	keeps("already the best", func(r *programmeSourceResult) { r.best = true })
	keeps("breaks cut for this file", func(r *programmeSourceResult) { r.candidate.Item.BreakReleaseID = "x" })
	keeps("nearly over", func(r *programmeSourceResult) { r.offset = 2*time.Hour - time.Minute })
	keeps("unknown length", func(r *programmeSourceResult) { r.info.Estimated = true })
	p.sourceStateLocked("failed").excluded[core.MovieKey(1)] = []string{"best"}
	keeps("failed", func(*programmeSourceResult) {})
}
