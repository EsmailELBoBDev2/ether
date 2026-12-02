package stream

import (
	"slices"
	"testing"
)

func TestBuildFFmpegArgsMapsOneAudioTrack(t *testing.T) {
	cfg := encoderConfig{FPS: 24, OutWidth: 1920, OutHeight: 1080, BitrateKbps: 6000}
	cfg.PartDuration = 250_000_000
	args := buildFFmpegArgs(cfg, "", 1920, 1080, videoSpec{URL: "http://127.0.0.1/clip.m2ts"})
	var maps []string
	for i, a := range args {
		if a == "-map" && i+1 < len(args) {
			maps = append(maps, args[i+1])
		}
	}
	if !slices.Equal(maps, []string{"[v]", "0:a:0?"}) {
		t.Fatalf("maps = %q, want one video and at most one audio track", maps)
	}
}
