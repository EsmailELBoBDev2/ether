package transcode

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

func TestContinuousCopyFarSeekSkipsRedundantProbes(t *testing.T) {
	const (
		origin = 1*time.Hour + 59*time.Minute + 35*time.Second + 710*time.Millisecond
		next   = origin + 5*time.Second
		seekAt = 1*time.Hour + 59*time.Minute + 38*time.Second
	)
	baseInfo := core.MediaInfo{
		Container:   "mp4",
		Duration:    2*time.Hour + 35*time.Minute,
		BitrateKbps: 65000,
		Streams: []core.StreamInfo{
			{Index: 0, Type: "video", Codec: "hevc", Width: 3840, Height: 2160, FrameRate: 23.976, BitDepth: 10, ColorTransfer: "smpte2084", ColorPrimaries: "bt2020"},
			{Index: 1, Type: "audio", Codec: "eac3", Channels: 6, SampleRate: 48000},
		},
	}
	decision := core.Decision{
		Kind:            core.DecisionRemux,
		VideoCopy:       true,
		VideoCodec:      "hevc",
		AudioCopy:       true,
		AudioCodec:      "eac3",
		AudioStream:     1,
		AudioChannels:   6,
		AudioSampleRate: 48000,
		SubtitleStream:  -1,
		Container:       ContainerFMP4,
	}
	csvOrigin := "packet,7175.710000,7175.626667,K__\n" +
		"packet,7175.751708,7175.668375,___\n" +
		"packet,7180.710000,7180.626667,K__\n" +
		"format,0.000000\n"

	t.Run("indexed local copy uses zero ffprobe calls", func(t *testing.T) {
		fr := newFakeRunner()
		m := newTestManager(t, fr, config.Transcode{})
		info := baseInfo
		info.Keyframes = []core.KeyframePoint{
			{Offset: 4096, Time: 0},
			{Offset: 58925776896, Time: origin},
			{Offset: 58965776896, Time: next},
		}
		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:           "vela-indexed-farseek",
			InputURL:            "http://127.0.0.1:9999/src/s/tok",
			Info:                info,
			Decision:            decision,
			StartOffset:         seekAt,
			LazyStart:           true,
			Continuous:          true,
			AdaptiveHLS:         true,
			AdaptiveUnavailable: "local_video_copy",
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()
		if len(fr.probeCalls) != 0 {
			t.Fatalf("expected 0 ffprobe calls for indexed copy seek, got %d: %v", len(fr.probeCalls), fr.probeCalls)
		}
		if s.TimelineOrigin() != origin {
			t.Fatalf("TimelineOrigin = %v, want %v", s.TimelineOrigin(), origin)
		}
		if got := s.plan.Dur(0); got != next-origin {
			t.Fatalf("opening segment duration = %v, want %v", got, next-origin)
		}
	})

	t.Run("unindexed far seek runs only direct copy-origin probe and skips sampleCopyIndex", func(t *testing.T) {
		fr := newFakeRunner()
		fr.probeJSON = []string{csvOrigin}
		m := newTestManager(t, fr, config.Transcode{})
		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:           "vela-unindexed-farseek",
			InputURL:            "http://127.0.0.1:9999/src/s/tok",
			Info:                baseInfo,
			Decision:            decision,
			StartOffset:         seekAt,
			LazyStart:           true,
			Continuous:          true,
			AdaptiveHLS:         true,
			AdaptiveUnavailable: "local_video_copy",
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()
		if len(fr.probeCalls) != 1 {
			t.Fatalf("expected exactly 1 ffprobe call (copy origin only, no sampleCopyIndex), got %d: %v", len(fr.probeCalls), fr.probeCalls)
		}
		joined := strings.Join(fr.probeCalls[0], " ")
		if !strings.Contains(joined, "-read_intervals +7178.000%+6.500") {
			t.Fatalf("expected direct MP4 read_intervals +7178.000%%+6.500, got: %s", joined)
		}
		if !strings.Contains(joined, "-probesize 524288") {
			t.Fatalf("expected bounded -probesize 524288, got: %s", joined)
		}
		if s.TimelineOrigin() != origin {
			t.Fatalf("TimelineOrigin = %v, want %v", s.TimelineOrigin(), origin)
		}
		if got := s.plan.Dur(0); got != next-origin {
			t.Fatalf("opening segment duration = %v, want %v", got, next-origin)
		}
	})

	t.Run("unindexed adaptive far seek skips impossible complete-title sampleCopyIndex", func(t *testing.T) {
		fr := newFakeRunner()
		fr.probeJSON = []string{csvOrigin}
		m := newTestManager(t, fr, config.Transcode{})
		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:         "vela-adaptive-farseek",
			InputURL:          "http://127.0.0.1:9999/src/s/tok",
			Info:              baseInfo,
			Decision:          decision,
			StartOffset:       seekAt,
			LazyStart:         true,
			Continuous:        true,
			AdaptiveHLS:       true,
			AdaptiveEncodeTop: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()
		if len(fr.probeCalls) != 1 {
			t.Fatalf("expected exactly 1 ffprobe call on adaptive far seek, got %d: %v", len(fr.probeCalls), fr.probeCalls)
		}
	})

	t.Run("unindexed long-GOP retry extends forward from measured origin", func(t *testing.T) {
		fr := newFakeRunner()
		fr.probeJSON = []string{
			// First 6.5s window sees origin but GOP is 10s so next is outside window.
			"packet,7175.710000,7175.626667,K__\nformat,0.000000\n",
			"packet,7175.710000,7175.626667,K__\npacket,7185.710000,7185.626667,K__\nformat,0.000000\n",
		}
		m := newTestManager(t, fr, config.Transcode{})
		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:           "vela-longgop-farseek",
			InputURL:            "http://127.0.0.1:9999/src/s/tok",
			Info:                baseInfo,
			Decision:            decision,
			StartOffset:         seekAt,
			LazyStart:           true,
			Continuous:          true,
			AdaptiveHLS:         true,
			AdaptiveUnavailable: "local_video_copy",
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()
		if len(fr.probeCalls) != 2 {
			t.Fatalf("expected 2 copy-origin attempts (no sampleCopyIndex), got %d: %v", len(fr.probeCalls), fr.probeCalls)
		}
		second := strings.Join(fr.probeCalls[1], " ")
		if !strings.Contains(second, "-read_intervals +7175.710%+20.000") {
			t.Fatalf("expected retry from measured origin +7175.710%%+20.000, got: %s", second)
		}
		if got := s.plan.Dur(0); got != 10*time.Second {
			t.Fatalf("opening segment duration = %v, want 10s", got)
		}
	})

	t.Run("sparse or shifted index falls back to ffprobe", func(t *testing.T) {
		sparse := baseInfo
		sparse.Keyframes = []core.KeyframePoint{
			{Offset: 4096, Time: 0},
			{Offset: 58925776896, Time: origin},
			{Offset: 59925776896, Time: origin + 60*time.Second},
		}
		if _, ok := indexedCopyOrigin(sparse, seekAt); ok {
			t.Fatal("sparse keyframe index (>20s GOP) should fall back to ffprobe")
		}
		shifted := baseInfo
		shifted.Keyframes = []core.KeyframePoint{
			{Offset: 4096, Time: 5 * time.Second},
			{Offset: 58925776896, Time: origin},
			{Offset: 58965776896, Time: next},
		}
		if _, ok := indexedCopyOrigin(shifted, seekAt); ok {
			t.Fatal("shifted keyframe index (first keyframe >100ms) should fall back to ffprobe")
		}
	})
}
