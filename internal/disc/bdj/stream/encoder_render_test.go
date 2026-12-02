package stream

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/disc"
)

// TestCompositeRendersVideoAtDeviceSizes encodes a real 1080p clip under the
// transparent 1920x1080 BD-J canvas at phone and tablet output sizes. Scaling
// the canvas to a size that is not exactly 16:9 used to give the overlay a
// non-square sample aspect, the overlay filter then produced an odd-width frame
// that libx264 refused, and the encoder fell back to overlay-only output: every
// iPad frame was black. The clip's video starts 0.18s after its audio, like a
// disc clip, so the first part must also stay within PART-TARGET.
func TestCompositeRendersVideoAtDeviceSizes(t *testing.T) {
	ffmpeg, _ := requireFFmpeg(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	dir := t.TempDir()
	out, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error",
		"-itsoffset", "0.18", "-f", "lavfi", "-i", "testsrc2=s=1920x1080:r=24000/1001:d=4",
		"-f", "lavfi", "-i", "sine=f=440:d=4",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "24",
		"-c:a", "ac3", "-f", "mpegts", filepath.Join(dir, "clip.m2ts")).CombinedOutput()
	if err != nil {
		t.Fatalf("generate clip: %v: %s", err, out)
	}
	clips := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer clips.Close()

	for _, vp := range []disc.Viewport{
		{Width: 1366, Height: 1024}, // iPad landscape
		{Width: 1024, Height: 1366}, // iPad portrait
		{Width: 844, Height: 390},   // phone landscape
		{Width: 390, Height: 844},   // phone portrait
	} {
		w, h := negotiateStreamSize(vp)
		t.Run(fmt.Sprintf("%dx%d", vp.Width, vp.Height), func(t *testing.T) {
			canvas := NewCanvas(defaultCanvasWidth, defaultCanvasHeight)
			buf := newLiveHLSBuffer(250*time.Millisecond, 2, 12)
			defer buf.Close()
			enc := newEncoderPipeline(ctx, encoderConfig{
				FFmpegPath: ffmpeg, HWAccel: "none", OutWidth: w, OutHeight: h,
				FPS: 24, PartDuration: 250 * time.Millisecond,
			}, canvas, buf, newLatencyTracker())
			defer enc.Close()
			if err := enc.SetVideo(videoSpec{URL: clips.URL + "/clip.m2ts"}); err != nil {
				t.Fatal(err)
			}
			if err := enc.Start(); err != nil {
				t.Fatal(err)
			}
			readyCtx, readyCancel := context.WithTimeout(ctx, 20*time.Second)
			defer readyCancel()
			if err := buf.WaitReady(readyCtx); err != nil {
				t.Fatalf("stream never became ready: %v", err)
			}

			buf.mu.Lock()
			init := buf.inits[buf.segments[0].InitVersion]
			var media []byte
			for _, seg := range buf.segments {
				if seg.InitVersion != buf.segments[0].InitVersion {
					break
				}
				media = append(media, seg.Data...)
				for _, p := range seg.Parts {
					if p.Duration > buf.partTarget {
						t.Errorf("part %d-%d is %v, over the %v PART-TARGET", p.MSN, p.Index, p.Duration, buf.partTarget)
					}
				}
			}
			buf.mu.Unlock()

			dec := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error",
				"-i", "pipe:0", "-vf", "select='not(mod(n\\,12))'", "-fps_mode", "passthrough",
				"-f", "rawvideo", "-pix_fmt", "gray", "pipe:1")
			dec.Stdin = bytes.NewReader(append(init, media...))
			var stderr bytes.Buffer
			dec.Stderr = &stderr
			luma, err := dec.Output()
			if err != nil {
				t.Fatalf("decode output: %v: %s", err, stderr.String())
			}
			frame := w * h
			if len(luma) < frame || len(luma)%frame != 0 {
				t.Fatalf("decoded %d bytes, want whole %dx%d frames (encoder fell back to another size?)", len(luma), w, h)
			}
			for i := 0; i < len(luma)/frame; i++ {
				var sum int
				for _, y := range luma[i*frame : (i+1)*frame] {
					sum += int(y)
				}
				if mean := sum / frame; mean < 40 {
					t.Fatalf("sampled frame %d at %dx%d has mean luma %d: black instead of the clip", i, w, h, mean)
				}
			}
		})
	}
}
