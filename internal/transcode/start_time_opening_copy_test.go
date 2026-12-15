package transcode

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

func uniformKeyframes(total, step time.Duration) []core.KeyframePoint {
	var pts []core.KeyframePoint
	for at := time.Duration(0); at < total; at += step {
		pts = append(pts, core.KeyframePoint{Time: at, Offset: int64(at / time.Millisecond)})
	}
	return pts
}

func TestIndexedCopyOpeningFMP4AndMatroska(t *testing.T) {
	const inputURL = "http://127.0.0.1:9999/src/opening/tok"

	baseDecision := func(container string) core.Decision {
		return core.Decision{
			Kind:            core.DecisionRemux,
			VideoCopy:       true,
			VideoCodec:      "hevc",
			AudioCopy:       true,
			AudioCodec:      "eac3",
			AudioStream:     1,
			AudioChannels:   6,
			AudioSampleRate: 48000,
			SubtitleStream:  -1,
			Container:       container,
		}
	}

	t.Run("indexed fMP4 copy shortens opening to 3 GOPs on one continuous copy run", func(t *testing.T) {
		fr := newFakeRunner()
		m := newTestManager(t, fr, config.Transcode{})
		info := copySampleSkipInfo(80000)
		info.Keyframes = uniformKeyframes(info.Duration, 1500*time.Millisecond)

		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:          "fmp4-indexed-opening",
			InputURL:           inputURL,
			Info:               info,
			Decision:           baseDecision(ContainerFMP4),
			IndexedCopyOpening: 3,
			LazyStart:          true,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()

		if s.plan == nil || !s.plan.shortOpening || !s.plan.Keyframed() {
			t.Fatalf("expected shortOpening+Keyframed plan, got %+v", s.plan)
		}
		if s.plan.rampSegs != 0 || s.plan.NextChange(0) != -1 {
			t.Fatalf("expected single continuous copy run without ramp switch, got rampSegs=%d nextChange=%d", s.plan.rampSegs, s.plan.NextChange(0))
		}
		if s.startupSegments != 1 {
			t.Fatalf("startupSegments = %d, want 1", s.startupSegments)
		}
		for i := range 3 {
			if got := s.plan.Dur(i); got != 1500*time.Millisecond {
				t.Errorf("plan.Dur(%d) = %v, want 1.5s", i, got)
			}
			if got := s.plan.ModeAt(i); got != ModeCopy {
				t.Errorf("plan.ModeAt(%d) = %v, want ModeCopy", i, got)
			}
		}
		if got := s.plan.Dur(3); got != 4500*time.Millisecond {
			t.Errorf("plan.Dur(3) = %v, want 4.5s (4s snapped to 1.5s GOP grid)", got)
		}
		if !s.openingNote.shortened || s.openingNote.plan != openingShortenedCopy {
			t.Errorf("openingNote = %+v, want shortened=%v plan=%q", s.openingNote, true, openingShortenedCopy)
		}
	})

	t.Run("indexed non-Android Matroska copy also shortens opening", func(t *testing.T) {
		fr := newFakeRunner()
		m := newTestManager(t, fr, config.Transcode{})
		info := copySampleSkipInfo(80000)
		info.Keyframes = uniformKeyframes(info.Duration, 2*time.Second)

		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:          "mkv-non-android-opening",
			InputURL:           inputURL,
			Info:               info,
			Decision:           baseDecision(ContainerMatroska),
			IndexedCopyOpening: 3,
			LazyStart:          true,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()

		if s.plan == nil || !s.openingNote.shortened || s.plan.Dur(0) != 2*time.Second || s.plan.Dur(1) != 2*time.Second || s.plan.Dur(2) != 2*time.Second || s.plan.Dur(3) != 4*time.Second {
			t.Fatalf("unexpected non-Android MKV opening plan: note=%+v durs=%v", s.openingNote, s.plan)
		}
	})

	t.Run("high bitrate fMP4 copy adopts landed keyframes and shortens opening without packet sample", func(t *testing.T) {
		fr := newFakeRunner()
		m := newTestManager(t, fr, config.Transcode{})
		landed := uniformKeyframes(60*time.Second, 2*time.Second)
		lease := &startTimeIndexedInput{
			testEncoderInput: newTestEncoderInput(inputURL, false),
			await: func(ctx context.Context, _ int) []core.KeyframePoint {
				if ctx.Err() == nil {
					t.Error("expected non-blocking landedInputKeyframes check for fMP4")
				}
				return landed
			},
		}

		hs, err := m.StartHLS(t.Context(), core.HLSRequest{
			SessionID:          "fmp4-landed-opening",
			InputURL:           inputURL,
			InputLease:         lease,
			Info:               copySampleSkipInfo(80000),
			Decision:           baseDecision(ContainerFMP4),
			IndexedCopyOpening: 3,
			LazyStart:          true,
		})
		if err != nil {
			t.Fatal(err)
		}
		s := hs.(*Session)
		defer s.Close()

		fr.mu.Lock()
		calls := append([][]string(nil), fr.probeCalls...)
		fr.mu.Unlock()
		if hasPacketSampleProbe(calls) {
			t.Fatalf("unexpected doomed packet sample probe on high-bitrate fMP4 copy: %v", calls)
		}
		if !s.openingNote.shortened || s.plan == nil || s.plan.Dur(0) != 2*time.Second || s.plan.Dur(1) != 2*time.Second || s.plan.Dur(2) != 2*time.Second || s.plan.Dur(3) != 4*time.Second {
			t.Fatalf("expected shortened 2s fMP4 opening after landed keyframes, got note=%+v plan=%+v", s.openingNote, s.plan)
		}
	})

	t.Run("guards keep steady timeline when IndexedCopyOpening is ineligible or GOPs cannot shorten", func(t *testing.T) {
		info2s := copySampleSkipInfo(80000)
		info2s.Keyframes = uniformKeyframes(info2s.Duration, 2*time.Second)

		info5s := copySampleSkipInfo(80000)
		info5s.Keyframes = uniformKeyframes(info5s.Duration, 5*time.Second)

		cases := []struct {
			name string
			req  core.HLSRequest
		}{
			{
				name: "not opted in",
				req: core.HLSRequest{
					SessionID: "fmp4-opt-out", InputURL: inputURL, Info: info2s,
					Decision: baseDecision(ContainerFMP4), LazyStart: true,
				},
			},
			{
				name: "non-zero start offset",
				req: core.HLSRequest{
					SessionID: "fmp4-seek", InputURL: inputURL, Info: info2s,
					Decision: baseDecision(ContainerFMP4), StartOffset: 20 * time.Second,
					IndexedCopyOpening: 3, LazyStart: true,
				},
			},
			{
				name: "explicit segment duration",
				req: core.HLSRequest{
					SessionID: "fmp4-segdur", InputURL: inputURL, Info: info2s,
					Decision: baseDecision(ContainerFMP4), SegmentDuration: 4 * time.Second,
					IndexedCopyOpening: 3, LazyStart: true,
				},
			},
			{
				name: "MPEG-TS container ignores IndexedCopyOpening",
				req: core.HLSRequest{
					SessionID: "ts-indexed-ignored", InputURL: inputURL, Info: info2s,
					Decision: baseDecision(ContainerMPEGTS), IndexedCopyOpening: 3, LazyStart: true,
				},
			},
			{
				name: "long GOPs cannot shorten below 4s steady grid",
				req: core.HLSRequest{
					SessionID: "fmp4-long-gop", InputURL: inputURL, Info: info5s,
					Decision: baseDecision(ContainerFMP4), IndexedCopyOpening: 3, LazyStart: true,
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fr := newFakeRunner()
				m := newTestManager(t, fr, config.Transcode{})
				hs, err := m.StartHLS(t.Context(), tc.req)
				if err != nil {
					t.Fatal(err)
				}
				s := hs.(*Session)
				defer s.Close()

				if s.openingNote.shortened {
					t.Fatalf("expected openingNote.shortened=false, got %+v (durs=%v)", s.openingNote, s.plan.durs)
				}
				if s.plan.Dur(0) < 4*time.Second {
					t.Fatalf("expected steady >=4s seg0, got %v", s.plan.Dur(0))
				}
			})
		}
	})
}
