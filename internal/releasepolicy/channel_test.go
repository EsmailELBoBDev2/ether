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
			if got := ChannelSourceAllowed(r, 2*time.Hour, 6000); got != tc.allowed {
				t.Fatalf("allowed=%v want %v", got, tc.allowed)
			}
		})
	}
}

func TestChannelUpgradeExactMediaGate(t *testing.T) {
	r := core.Release{Name: "Movie.2024.1080p.BluRay.Remux.HEVC.mkv"}
	info := core.MediaInfo{Container: "mkv", Duration: time.Hour, Streams: []core.StreamInfo{
		{Type: "video", Codec: "hevc", Profile: "Main 10", Width: 1920, Height: 1080, BitDepth: 10, ColorTransfer: "bt709"},
	}}
	sdr := core.ChannelSourceUpgrade{MaxHeight: 1080}
	advanced := core.ChannelSourceUpgrade{MaxHeight: 2160, HDR: true}
	if ChannelSourceAllowed(r, time.Hour, 6000) || !ChannelUpgradeMediaAllowed(r, r.Name, info, sdr) {
		t.Fatal("an SDR remux should require the optional path")
	}
	info.Streams[0].ColorTransfer = ""
	if ChannelUpgradeMediaAllowed(r, r.Name, info, sdr) {
		t.Fatal("unknown transfer passed as SDR")
	}
	info.Streams[0].ColorTransfer = "smpte2084"
	if ChannelUpgradeMediaAllowed(r, r.Name, info, sdr) || !ChannelUpgradeMediaAllowed(r, r.Name, info, advanced) {
		t.Fatal("HDR readiness did not govern 1080p HDR")
	}
	info.Streams[0].Width, info.Streams[0].Height = 3840, 2160
	info.Streams[0].ColorTransfer = "bt709"
	if ChannelUpgradeMediaAllowed(r, r.Name, info, sdr) || !ChannelUpgradeMediaAllowed(r, r.Name, info, advanced) {
		t.Fatal("readiness checked the tag instead of the actual 4K file")
	}
	if ChannelUpgradeMediaAllowed(r, "Movie.2024.2160p.BDISO", info, advanced) {
		t.Fatal("disc source passed the optional gate")
	}
	info.Streams[0].Stereo3D = "SBS"
	if ChannelUpgradeMediaAllowed(r, r.Name, info, advanced) {
		t.Fatal("stereoscopic source passed the optional gate")
	}
}
