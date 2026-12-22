package livetv

import (
	"context"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// numberedDecoder numbers its pictures and their sound, makes a fixed number a
// second, and can be silent once.
type numberedDecoder struct {
	*broadcastFakeDecoder
	perSecond int
	silentAt  int64
	silent    time.Duration
}

func (d *numberedDecoder) Next(ctx context.Context) (transcode.RawFrame, error) {
	wait := time.Second / time.Duration(d.perSecond)
	if d.silentAt > 0 && d.tick == d.silentAt {
		wait += d.silent
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		return transcode.RawFrame{}, ctx.Err()
	case <-d.closed:
		return transcode.RawFrame{}, io.EOF
	}
	n := byte(d.tick % 100)
	f := transcode.RawFrame{Video: make([]byte, d.format.Width*d.format.Height*3/2), PCM: make([]byte, tickSamples(d.format, d.tick)*4)}
	d.tick++
	f.Video[0] = n + 1
	for i := 1; i < len(f.PCM); i += 2 {
		f.PCM[i] = n + 1
	}
	return f, nil
}

type numberRunner struct {
	broadcastFakeRunner
	mu    sync.Mutex
	pairs [][2]byte // picture and the end of its sound
}

type numberEncoder struct {
	*broadcastFakeEncoder
	r *numberRunner
}

func (r *numberRunner) StartEncoder(ctx context.Context, req transcode.EncoderRequest) (transcode.ContinuousEncoder, error) {
	e, err := r.broadcastFakeRunner.StartEncoder(ctx, req)
	return &numberEncoder{e.(*broadcastFakeEncoder), r}, err
}

func (e *numberEncoder) Write(_ context.Context, f transcode.RawFrame) error {
	e.r.mu.Lock()
	defer e.r.mu.Unlock()
	e.r.pairs = append(e.r.pairs, [2]byte{f.Video[0], f.PCM[len(f.PCM)-1]})
	return nil
}

// A 4K decoder is hardly faster than the film. When it starts late, or its source
// was silent for a moment, the film goes on where it is, with its sound. A 1080p
// decoder is fast enough to return to the schedule, and does.
func TestLateFilmStaysOnAir(t *testing.T) {
	large := transcode.RawFormat{Width: 2048, Height: 1152, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: "yuv420p"}
	for _, tc := range []struct {
		name      string
		format    transcode.RawFormat
		opening   time.Duration
		perSecond int
		silentAt  int64
		silent    time.Duration
		still     int  // pictures that may stand still
		behind    bool // stays behind the schedule
	}{
		{name: "4K opens slowly", format: large, opening: time.Second, perSecond: 41, behind: true},
		{name: "4K source silent in the middle", format: large, opening: time.Second, perSecond: 41, silentAt: 200, silent: 2 * time.Second, still: 60, behind: true},
		{name: "1080p opens slowly", format: smallBroadcastFormat(), opening: time.Second, perSecond: 300, still: 45},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				origin, opens := time.Now(), 0
				film := broadcastPlan{id: "film", element: "programme", programme: true, mediaKey: 1, start: origin.Add(-time.Minute), end: origin.Add(time.Hour), open: func(context.Context) (transcode.Decoder, func(), error) {
					opens++
					began := time.Now()
					time.Sleep(tc.opening)
					return &overlayDecoder{Decoder: &numberedDecoder{broadcastFakeDecoder: &broadcastFakeDecoder{format: tc.format, closed: make(chan struct{})}, perSecond: tc.perSecond, silentAt: tc.silentAt, silent: tc.silent}, format: tc.format, wallStart: began}, nil, nil
				}}
				runner := &numberRunner{}
				b, err := newBroadcast(t.Context(), runner, broadcastFakePlanner{plan: film}, tc.format)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := b.addRendition(t.Context(), "main", core.Decision{}); err != nil {
					t.Fatal(err)
				}
				b.start()
				time.Sleep(20 * time.Second)
				synctest.Wait()
				b.close()
				if opens != 1 {
					t.Errorf("opened the film %d times, want once", opens)
				}
				still, aired := 0, 0
				var last byte
				moving := false // a cut fades the sound of its first picture
				for i, p := range runner.pairs {
					switch {
					case p[0] == last || p[0] == 0:
						if last != 0 {
							still++
						}
						moving = false
					default:
						if !tc.behind && last != 0 { // it may jump, but only ahead
							aired += int(p[0]+100-last) % 100
						} else {
							aired++
						}
						if last != 0 && tc.behind && p[0] != last%100+1 {
							t.Fatalf("tick %d: picture %d after %d", i, p[0], last)
						}
						if moving && p[1] != p[0] {
							t.Fatalf("tick %d: picture %d with the sound of %d", i, p[0], p[1])
						}
						last, moving = p[0], true
					}
				}
				t.Logf("%d ticks, %d still, film at picture %d", len(runner.pairs), still, aired)
				if still > tc.still {
					t.Errorf("%d pictures stood still, want at most %d", still, tc.still)
				}
				if aired < 400 {
					t.Errorf("the film got to picture %d", aired)
				}
				if !tc.behind && aired < 590 {
					t.Errorf("the film is at picture %d after 20 s, behind the schedule", aired)
				}
			})
		})
	}
}
