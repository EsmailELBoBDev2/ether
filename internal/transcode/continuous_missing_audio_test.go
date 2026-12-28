package transcode

import (
	"context"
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
