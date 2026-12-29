package transcode

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"testing/synctest"
	"time"
)

func TestLiveOpeningPicturesWithoutSound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &continuousProcess{ctx: ctx, done: make(chan struct{}), stderr: newTailBuffer(256)}
		aq, vq := make(chan decoderBuffer, 1), make(chan decoderBuffer, liveAudioStarved)
		for range cap(vq) {
			vq <- decoderBuffer{data: []byte{1}}
		}
		d := &continuousDecoder{alone: &soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}}}
		d.audioStart.Store(-1)
		time.AfterFunc(12*time.Second, func() { cancel(); close(p.done) })
		var pcm []byte
		skip, err := d.alignAudio(p, aq, vq, &pcm, 0, 40*time.Millisecond)
		if err != nil || skip || len(pcm) != d.alone.need() {
			t.Fatalf("channel lost while pictures waited: skip=%v sound=%d err=%v", skip, len(pcm), err)
		}
		for _, b := range pcm {
			if b != 0 {
				t.Fatal("expected silence")
			}
		}
		for range 25 {
			pcm = nil
			if skip, err = d.alignAudio(p, aq, vq, &pcm, 0, 40*time.Millisecond); err != nil || skip || len(pcm) != d.alone.need() {
				t.Fatal("lost picture before sound returned")
			}
		}
		pcm = nil
		d.audioStart.Store(int64(time.Second))
		real := make([]byte, d.alone.need())
		real[0] = 7
		aq <- decoderBuffer{data: real}
		if skip, err = d.alignAudio(p, aq, vq, &pcm, time.Second, 40*time.Millisecond); err != nil || skip || len(pcm) != len(real) || pcm[0] != 7 {
			t.Fatal("first real sound was not played")
		}
	})
}

func TestLiveEmptyAudioPID(t *testing.T) {
	e := newRealEnv(t, WithoutHWDetection())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ts, err := exec.CommandContext(ctx, e.ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:d=20", "-f", "lavfi", "-i", "sine=sample_rate=48000:d=20", "-c:v", "libx264", "-preset", "ultrafast", "-bf", "0", "-g", "25", "-c:a", "aac", "-mpegts_start_pid", "0x100", "-f", "mpegts", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Leave the audio stream in the program map, omit its packets.
	var media []byte
	for ; len(ts) >= 188; ts = ts[188:] {
		if int(ts[1]&31)<<8|int(ts[2]) != 0x101 {
			media = append(media, ts[:188]...)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		if _, err := w.Write(media); err == nil {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	f := RawFormat{Width: 160, Height: 90, FPSNum: 25, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: "yuv420p"}
	d, err := e.m.StartDecoder(ctx, DecoderRequest{InputURL: srv.URL + "/live.ts", InputFormat: "mpegts", Format: f, Live: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for i := range 13 * 25 {
		frame, err := d.Next(ctx)
		if err != nil || len(frame.Video) == 0 || len(frame.PCM) != 48000*4/25 {
			t.Fatalf("tick %d, video %d, PCM %d, err %v", i, len(frame.Video), len(frame.PCM), err)
		}
		frame.ReleaseVideo()
	}
}

func TestLiveOnePictureThenNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &continuousProcess{ctx: ctx, done: make(chan struct{}), stderr: newTailBuffer(256)}
		d := &continuousDecoder{alone: &soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}}}
		d.audioStart.Store(-1)
		time.AfterFunc(12*time.Second, func() { cancel(); close(p.done) })
		var pcm []byte
		began := time.Now()
		skip, err := d.alignAudio(p, make(chan decoderBuffer), make(chan decoderBuffer), &pcm, 0, 40*time.Millisecond)
		if skip || err != nil || len(pcm) != d.alone.need() || time.Since(began) > liveStarvedAfter {
			t.Fatalf("first picture held %v for silent input: %v", time.Since(began), err)
		}
	})
}

func TestLiveLateSoundKeepsPictures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &continuousProcess{ctx: t.Context()}
		aq, vq := make(chan decoderBuffer, 1), make(chan decoderBuffer)
		f := RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}
		a := soundAlone{format: f}
		d := &continuousDecoder{alone: &a}
		d.audioStart.Store(-1)
		for tick := 0; tick <= 95; tick++ {
			if tick == 75 {
				d.audioStart.Store(int64(3800 * time.Millisecond))
				real := make([]byte, a.need())
				real[0] = 7
				aq <- decoderBuffer{data: real}
			}
			if tick == 0 || d.silentOpening {
				skip, err := d.alignAudio(p, aq, vq, &a.pcm, time.Duration(tick)*40*time.Millisecond, 40*time.Millisecond)
				if err != nil || skip {
					t.Fatalf("lost picture %d: %v", tick, err)
				}
			}
			if len(a.pcm) < a.need() {
				t.Fatalf("empty sound at picture %d", tick)
			}
			if real := a.take()[0] == 7; real != (tick == 95) {
				t.Fatalf("sound out of time at picture %d", tick)
			}
		}
	})
}

func TestLiveAudioAfterBurst(t *testing.T) {
	for _, tc := range []struct {
		name      string
		decoded   time.Duration
		start, at int
	}{
		{"six second burst", 800 * time.Millisecond, 0, 150},
		{"sound ahead", 800 * time.Millisecond, 75, 1},
		{"ordinary", 500 * time.Millisecond, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &continuousProcess{ctx: t.Context()}
				aq, vq := make(chan decoderBuffer, 170), make(chan decoderBuffer)
				a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}}
				d := &continuousDecoder{alone: &a}
				d.audioStart.Store(-1)
				time.AfterFunc(tc.decoded, func() {
					d.audioStart.Store(int64(tc.start) * int64(40*time.Millisecond))
					for n := tc.start; n <= 160; n++ {
						aq <- decoderBuffer{data: bytes.Repeat([]byte{byte(n + 1)}, 48000*4/25)}
					}
				})
				start := time.Now()
				for tick := 0; tick <= max(tc.at, tc.start); tick++ {
					if tick == tc.at {
						time.Sleep(time.Until(start.Add(tc.decoded)))
						synctest.Wait()
						d.newestVideo.Store(int64(6 * time.Second))
					}
					if tick == 0 || d.silentOpening {
						if skip, err := d.alignAudio(p, aq, vq, &a.pcm, time.Duration(tick)*40*time.Millisecond, 40*time.Millisecond); skip || err != nil {
							t.Fatalf("lost picture %d: %v", tick, err)
						}
					}
					want := byte(0)
					if tick >= max(tc.at, tc.start) {
						want = byte(tick + 1)
					}
					if len(a.pcm) < a.need() {
						t.Fatalf("short tick at %d", tick)
					}
					if got := a.take(); !bytes.Equal(got, bytes.Repeat([]byte{want}, len(got))) {
						t.Fatalf("picture %d, first byte %d want %d", tick, got[0], want)
					}
				}
			})
		})
	}
}

func TestLiveAudioStopsWhileTrimming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &continuousProcess{ctx: ctx, done: make(chan struct{}), stderr: newTailBuffer(256)}
		aq := make(chan decoderBuffer, 1)
		a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}, ticks: 25}
		d := &continuousDecoder{alone: &a, silentOpening: true}
		aq <- decoderBuffer{data: make([]byte, a.need())}
		time.AfterFunc(12*time.Second, func() { cancel(); close(p.done) })
		start := time.Now()
		skip, err := d.alignAudio(p, aq, nil, &a.pcm, time.Second, 40*time.Millisecond)
		if skip || err != nil || len(a.pcm) != a.need() || time.Since(start) > 40*time.Millisecond {
			t.Fatalf("picture held %s during trim: %v", time.Since(start), err)
		}
	})
}

func TestLiveUnrelatedAudioClock(t *testing.T) {
	for _, silent := range []bool{false, true} {
		a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}}
		d := continuousDecoder{alone: &a, silentOpening: silent}
		d.audioStart.Store(int64(3 * time.Hour))
		aq := make(chan decoderBuffer, 1)
		real := bytes.Repeat([]byte{7}, a.need())
		aq <- decoderBuffer{data: real}
		skip, err := d.alignAudio(&continuousProcess{ctx: t.Context()}, aq, nil, &a.pcm, time.Second, 40*time.Millisecond)
		if skip || err != nil || !bytes.Equal(a.pcm, real) {
			t.Fatalf("unrelated clock changed opening, silent=%v", silent)
		}
	}
}

func TestLiveSoundArrivesSteadilyBehindPicture(t *testing.T) {
	for _, burst := range []int{0, 150} {
		for _, lag := range []time.Duration{300 * time.Millisecond, 800 * time.Millisecond} {
			t.Run(fmt.Sprintf("burst%d/%s", burst, lag), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := &continuousProcess{ctx: t.Context()}
					a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}}
					d := continuousDecoder{alone: &a}
					d.audioStart.Store(-1)
					aq := make(chan decoderBuffer, 250)
					const frame = 40 * time.Millisecond
					if skip, err := d.alignAudio(p, aq, nil, &a.pcm, 0, frame); skip || err != nil {
						t.Fatal(err)
					}
					a.take()
					start := time.Now()
					done := make(chan struct{})
					defer func() { <-done }()
					go func() {
						defer close(done)
						for n := 0; n <= burst+50; n++ {
							time.Sleep(time.Until(start.Add(lag + time.Duration(max(0, n-burst))*frame)))
							d.audioStart.Store(0)
							aq <- decoderBuffer{data: bytes.Repeat([]byte{byte(n + 1)}, 48000*4/25)}
						}
					}()
					for tick := 1; tick <= burst+50; tick++ {
						time.Sleep(time.Until(start.Add(time.Duration(max(0, tick-burst)) * frame)))
						synctest.Wait()
						if skip, err := d.alignAudio(p, aq, nil, &a.pcm, time.Duration(tick)*frame, frame); skip || err != nil {
							t.Fatalf("picture %d lost", tick)
						}
						got := a.take()[0]
						if got != 0 {
							if got != byte(tick+1) || time.Since(start) > 2*time.Second {
								t.Fatalf("picture %d sound %d after %s", tick, got, time.Since(start))
							}
							return
						}
					}
					t.Fatal("sound never caught the picture")
				})
			})
		}
	}
}
func TestLiveOpeningAudioStampLagsData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}, ticks: 150}
		d := continuousDecoder{alone: &a, silentOpening: true}
		d.audioStart.Store(-1)
		aq := make(chan decoderBuffer, 160)
		for n := 0; n < 160; n++ {
			aq <- decoderBuffer{data: bytes.Repeat([]byte{byte(n + 1)}, a.need())}
		}
		time.AfterFunc(80*time.Millisecond, func() { d.audioStart.Store(0) })
		for tick := 150; tick <= 152; tick++ {
			synctest.Wait()
			d.joinOpeningSound(t.Context(), aq, &a.pcm, time.Duration(tick)*40*time.Millisecond)
			if got := a.take()[0]; (tick < 152 && got != 0) || (tick == 152 && got != 153) {
				t.Errorf("picture %d first byte %d", tick, got)
			}
			time.Sleep(40 * time.Millisecond)
		}
	})
}

func TestLiveOpeningHoldStopsAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := soundAlone{format: RawFormat{SampleRate: 48000, Channels: 2, FPSNum: 25, FPSDen: 1}, ticks: 25}
		d := continuousDecoder{alone: &a, silentOpening: true}
		aq := make(chan decoderBuffer, 2)
		tick := func(n int) { aq <- decoderBuffer{data: bytes.Repeat([]byte{byte(n + 1)}, a.need())} }
		tick(0)
		tick(1)
		start := time.Now()
		d.joinOpeningSound(t.Context(), aq, &a.pcm, time.Second)
		if got := a.take()[0]; got != 0 || time.Since(start) != liveStarvedAfter {
			t.Fatalf("after stop %d at %s", got, time.Since(start))
		}
		start = time.Now()
		d.joinOpeningSound(t.Context(), aq, &a.pcm, 1040*time.Millisecond)
		if got := a.take()[0]; got != 0 || time.Since(start) != 0 {
			t.Fatal("waited again without data")
		}
		tick(2)
		tick(3)
		go func() {
			for n := 4; n <= 27; n++ {
				time.Sleep(40 * time.Millisecond)
				tick(n)
			}
		}()
		d.joinOpeningSound(t.Context(), aq, &a.pcm, 1080*time.Millisecond)
		if got := a.take()[0]; got != 28 || time.Since(start) > liveAlignLimit {
			t.Fatalf("after return %d at %s", got, time.Since(start))
		}
	})
}
