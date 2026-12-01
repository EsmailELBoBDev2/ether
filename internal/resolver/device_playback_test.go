package resolver

import (
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestAutoDevicePlaybackPreference(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		uhd, unavailable bool
		pin              string
	}{
		{name: "default", want: "hd"},
		{name: "4K client", uhd: true, want: "uhd"},
		{name: "off", mode: "off", want: "uhd"},
		{name: "strong", mode: "strong", want: "hd"},
		{name: "only", mode: "only", want: "hd"},
		{name: "strict pin", mode: "only", pin: "strict", want: "uhd"},
		{name: "preferred pin", mode: "only", pin: "preferred", want: "uhd"},
		{name: "no encoder overrides off", mode: "off", unavailable: true, want: "hd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Quality.Default = "test"
			cfg.Quality.DefaultAway = ""
			cfg.Quality.Rules = nil
			cfg.Quality.Profiles = []core.QualityProfile{{Name: "test", MaxHeight: 2160, AllowHDR: true}}
			cfg.Resolver.PreferDirectVersions = tc.mode
			cfg.Resolver.AlternativesPerResolution = true
			releases := []core.Release{
				rel("uhd", "The.Signal.1999.2160p.UHD.BluRay.HDR10.x265-GRP", 20000),
				rel("hd", "The.Signal.1999.1080p.WEB-DL.H264.AAC-GRP", 4000),
			}
			s := New(&fakeIndexer{releases: releases}, fakeHealth{}, nil, cfg, Options{})
			defer s.Close()
			s.SetVideoUnavailable(func() bool { return tc.unavailable })
			if tc.pin != "" {
				preferRelease(t, s, "uhd", tc.pin == "preferred")
			}
			caps := core.ClientCaps{MaxHeight: 1080, VideoCodecs: []string{"h264"}}
			if tc.uhd {
				caps.MaxHeight, caps.VideoCodecs, caps.HDR10 = 2160, []string{"hevc", "h264"}, true
			}
			req := core.ResolveRequest{Title: matrixTitle(), Client: caps}
			res, err := s.Resolve(t.Context(), req)
			if err != nil || res.Release.ID != tc.want {
				t.Fatalf("Resolve = %+v, %v; want %s", res, err, tc.want)
			}
			if tc.unavailable {
				for _, list := range []func() ([]core.ReleaseVariant, error){
					func() ([]core.ReleaseVariant, error) { return s.VersionSlots(t.Context(), req, core.MaxVariants, true) },
					func() ([]core.ReleaseVariant, error) { return s.Variants(t.Context(), req, core.MaxVariants) },
				} {
					versions, err := list()
					if err != nil || len(versions) < 2 || versions[0].Release.ID != "hd" || versions[1].Release.ID != "uhd" || versions[1].Availability != core.VersionUnavailable {
						t.Fatalf("version menu = %+v, %v", versions, err)
					}
				}
			}
		})
	}
}

func TestAutoVideoPlaybackUsesProbedFacts(t *testing.T) {
	cfg := testCfg()
	cfg.Transcode.VideoTranscoding = "off"
	s := New(&fakeIndexer{releases: []core.Release{
		rel("mislabeled", "The.Signal.1999.1080p.WEB-DL.H264.AAC-GRP", 4000),
	}}, fakeHealth{}, nil, cfg, Options{})
	defer s.Close()
	s.SetProbedMedia(func(core.Release) (core.MediaInfo, bool) {
		return core.MediaInfo{Container: "mkv", Streams: []core.StreamInfo{
			{Type: "video", Codec: "hevc", Width: 3840, Height: 2160, ColorTransfer: "smpte2084"},
		}}, true
	})
	_, err := s.Resolve(t.Context(), core.ResolveRequest{Title: matrixTitle(), Client: core.ClientCaps{MaxHeight: 1080, VideoCodecs: []string{"h264"}}})
	if !errors.Is(err, core.ErrVideoTranscodingDisabled) {
		t.Fatalf("Resolve = %v; want video transcoding disabled", err)
	}
}
