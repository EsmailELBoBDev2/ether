package plex

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// A 1080p bound on H.264 must not shrink HEVC that the same target carries.
func TestH264LimitKeepsHEVCPicture(t *testing.T) {
	const target = "add-transcode-target(type=videoProfile&context=all&protocol=hls&container=mkv&videoCodec=h264,hevc&audioCodec=aac,ac3,eac3)"
	const h264Only = "add-transcode-target(type=videoProfile&context=all&protocol=hls&container=mkv&videoCodec=h264&audioCodec=aac,ac3,eac3&replace=true)"
	limit := func(codec string) string {
		return "+add-limitation(scope=videoTranscodeTarget&scopeName=" + codec + "&context=streaming&protocol=hls&type=upperBound&name=video.width&value=1920)"
	}
	hevc := core.StreamInfo{Index: 0, Type: "video", Codec: "hevc", Width: 3840, Height: 1600, BitDepth: 10, Profile: "Main 10", Level: 150, ColorTransfer: "smpte2084", ColorPrimaries: "bt2020"}
	dv8 := hevc
	dv8.DolbyVision, dv8.DolbyVisionProfile, dv8.DolbyVisionCompatibilityID = true, 8, 1
	h264 := core.StreamInfo{Index: 0, Type: "video", Codec: "h264", Width: 3840, Height: 1600, BitDepth: 8, Profile: "High", Level: 51}

	atv := Request{Product: "Plex for Apple TV", Platform: "tvOS", Device: "Apple TV", Model: "11,1"}
	ios := Request{Product: "Plex for iOS", Platform: "iOS", Device: "iPhone", Model: "17,1"}
	for _, c := range []struct {
		name   string
		client Request
		extra  string
		mde    bool
		video  core.StreamInfo
		copied bool
	}{
		{"Apple TV Dolby Vision 8", atv, target, false, dv8, true},
		{"Apple TV HDR10", atv, target, false, hevc, true},
		{"iOS Dolby Vision 8", ios, target, false, dv8, true},
		{"Apple TV declared H264 limit", atv, target + limit("h264"), true, dv8, true},
		{"declared limit on both codecs", atv, target + limit("h264,hevc"), true, dv8, false},
		{"declared limit on every codec", atv, target + limit("*"), true, dv8, false},
		{"H264 source above its limit", atv, target, false, h264, false},
		{"target carries only H264", atv, h264Only, false, dv8, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture()
			defer f.srv.Close()
			f.playback.info = core.MediaInfo{Container: "mkv", Duration: 2 * time.Hour, BitrateKbps: 25000, Streams: []core.StreamInfo{
				c.video, {Index: 1, Type: "audio", Codec: "eac3", Channels: 6, SampleRate: 48000, BitrateKbps: 768},
			}}
			f.srv.setTranscoder(&samsungRealDecider{f.trans})
			pr := c.client
			pr.User, pr.ClientID, pr.ProfileExtra = &ownerUser, "codec-limits", c.extra
			p := playRequest{key: fightClub.Key, caps: pr.ClientCaps(0), sessionID: "codec-limits", protocol: core.ProtocolHLS, mde: c.mde, audioSel: -1, subSel: -1,
				opts: core.DecideOptions{DirectStream: true, AudioStream: -1, SubtitleStream: -1, Protocol: core.ProtocolHLS}}
			_, _, d, err := f.srv.prepare(context.Background(), &pr, &p)
			if err != nil {
				t.Fatal(err)
			}
			if d.VideoCopy != c.copied {
				t.Fatalf("video copied = %v, want %v: %s", d.VideoCopy, c.copied, d.Reason)
			}
			// 3840x1600 fitted to the 1920 bound is 800 lines.
			if !c.copied && (d.VideoCodec != "h264" || d.MaxHeight != 800) {
				t.Fatalf("encoded %s %dp, want h264 800p: %s", d.VideoCodec, d.MaxHeight, d.Reason)
			}
			if c.copied && strings.Contains(d.Reason, "exceeds") {
				t.Fatalf("H264 bound reported against copied HEVC: %s", d.Reason)
			}
		})
	}
}

func TestLimitTargetHeight(t *testing.T) {
	for _, c := range []struct {
		name, codecs, target string
		decoderOnly          bool
		height               int
		codecHeights         map[string]int
	}{
		{"one of two codecs", "h264", "h264,hevc", false, 0, map[string]int{"h264": 1080}},
		{"codec alias", "avc1", "h264,hevc", false, 0, map[string]int{"h264": 1080}},
		{"only codec", "h264", "h264", false, 1080, nil},
		{"both codecs", "hevc,h264", "h264,hevc", false, 1080, nil},
		{"every codec", "*", "h264,hevc", false, 1080, nil},
		{"unrestricted target", "h264", "*", false, 0, map[string]int{"h264": 1080}},
		{"codec outside the target", "av1,h264", "h264,hevc", false, 0, map[string]int{"h264": 1080}},
		{"Android TV decoder", "h264", "h264", true, 0, map[string]int{"h264": 1080}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var caps core.ClientCaps
			limitTargetHeight(&caps, c.codecs, c.target, 1080, c.decoderOnly, "test")
			if caps.MaxHeight != c.height || caps.ExplicitMaxHeight != (c.height > 0) || !maps.Equal(caps.VideoMaxHeights, c.codecHeights) {
				t.Fatalf("got height %d explicit %v codecs %v, want %d %v", caps.MaxHeight, caps.ExplicitMaxHeight, caps.VideoMaxHeights, c.height, c.codecHeights)
			}
		})
	}
}
