package releasepolicy

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestChannelSourcePolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		info    core.ReleaseInfo
		size    int64
		allowed bool
	}{
		{name: "Film.1999.1080p.WEB-DL.x264-GRP", size: 3_000_000_000, allowed: true},
		{name: "Film.1999.1080p.BluRay.x265-GRP", size: 3_000_000_000, allowed: true},
		{name: "Film.1999.720p.BluRay.x264-GRP", size: 1_000_000_000, allowed: true},
		{name: "Film.1999.2160p.WEB-DL.x265-GRP", size: 1_000_000_000},
		{name: "Film.1999.1080p.BluRay.REMUX.x264-GRP", size: 1_000_000_000},
		{name: "Film.1999.1080p.BDMV-GRP", size: 1_000_000_000},
		{name: "Film.1999.1080p.BluRay.iso", size: 1_000_000_000},
		{name: "Film.1999.1080p.COMPLETE.BLURAY-GRP", size: 1_000_000_000},
		{name: "Film.1999.1080p.BD50-GRP", size: 1_000_000_000},
		{name: "Film.1999.1080p.WEB-DL.x264-GRP", info: core.ReleaseInfo{Height: 2160}, size: 1_000_000_000},
		{name: "Film.1999.1080p.WEB-DL.x264-GRP", info: core.ReleaseInfo{Source: core.SourceRemux}, size: 1_000_000_000},
		{name: "Film.1999.1080p.WEB-DL.x264-GRP", size: 4_500_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := core.Release{Name: tc.name, Info: tc.info, Size: tc.size}
			if got := ChannelSourceAllowed(r, 2*time.Hour, core.ClientCaps{BroadcastBitrateKbps: 6000}); got != tc.allowed {
				t.Fatalf("allowed=%v want %v", got, tc.allowed)
			}
		})
	}
}

func TestPreloadedChannelSourcePolicy(t *testing.T) {
	caps := core.ClientCaps{BroadcastBitrateKbps: 3000, BroadcastPreloadSource: true}
	for _, tc := range []struct {
		name    string
		allowed bool
	}{
		{"Film.1999.1080p.WEB-DL.x264-GRP", true},
		{"Film.1999.1080p.BluRay.REMUX.x264-GRP", true},
		{"Film.1999.1080p.WEB-DL.HDR10.x265-GRP", false},
		{"Film.1999.1080p.WEB-DL.HLG.x265-GRP", false},
		{"Film.1999.1080p.WEB-DL.DV.x265-GRP", false},
		{"Film.1999.1080p.BDMV-GRP", false},
		{"Film.1999.1080p.3D.HSBS.x264-GRP", false},
		{"Film.1999.2160p.WEB-DL.x265-GRP", false},
	} {
		r := core.Release{Name: tc.name, Size: 12_000_000_000}
		if got := ChannelSourceAllowed(r, 90*time.Minute, caps); got != tc.allowed {
			t.Errorf("%s allowed=%v, want %v", tc.name, got, tc.allowed)
		}
	}
	r := core.Release{Name: "Film.1999.Pack", Size: 18_000_000_000}
	info := core.MediaInfo{Container: "mkv", Streams: []core.StreamInfo{{Type: "video", Width: 1920, Height: 1080, ColorTransfer: "bt709"}}}
	if !ChannelPreloadMediaAllowed(r, "Film.mkv", info) {
		t.Fatal("actual 1080p SDR member was blocked")
	}
	v := &info.Streams[0]
	v.ColorTransfer = "arib-std-b67"
	if ChannelPreloadMediaAllowed(r, "Film.mkv", info) {
		t.Fatal("opened HLG escaped the listing check")
	}
	v.ColorTransfer, v.DolbyVision = "bt709", true
	if ChannelPreloadMediaAllowed(r, "Film.mkv", info) {
		t.Fatal("opened Dolby Vision escaped the listing check")
	}
	v.DolbyVision, v.Width, v.Height = false, 3840, 2160
	if ChannelPreloadMediaAllowed(r, "Film.mkv", info) {
		t.Fatal("opened UHD escaped the listing check")
	}
}
