package sessions

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestNarrowsStartedDelivery(t *testing.T) {
	info := core.MediaInfo{BitrateKbps: 6000, Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1920, Height: 800}}}
	directPlay := core.Decision{Kind: core.DecisionDirectPlay}
	directStream := core.Decision{Kind: core.DecisionRemux, VideoCopy: true}
	encoded := core.Decision{Kind: core.DecisionTranscode, VideoCodec: "h264", MaxHeight: 720, BitrateKbps: 4000}
	both := core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 259800}
	unlimited := core.DecideOptions{DirectPlay: true, DirectStream: true}
	tests := []struct {
		name string
		prev core.DecideOptions
		next core.DecideOptions
		d    core.Decision
		info core.MediaInfo
		want bool
	}{
		// A Plex decision call offers direct play; the start request for the
		// direct-stream answer drops it, under a cap that moved slightly.
		{"start follows direct stream decision", both, core.DecideOptions{DirectStream: true, MaxBitrateKbps: 257567}, directStream, info, false},
		{"direct play dropped after direct play", both, core.DecideOptions{DirectStream: true, MaxBitrateKbps: 259800}, directPlay, info, true},
		{"direct stream dropped after direct stream", both, core.DecideOptions{MaxBitrateKbps: 259800}, directStream, info, true},
		{"direct stream dropped after encode", both, core.DecideOptions{MaxBitrateKbps: 259800}, encoded, info, false},
		{"bitrate below copied source", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 5000}, directStream, info, true},
		{"bitrate below encode", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 3000}, encoded, info, true},
		{"bitrate above encode", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 5000}, encoded, info, false},
		{"minor bitrate jitter on encode", core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 4000}, core.DecideOptions{DirectStream: true, MaxBitrateKbps: 3900}, encoded, info, false},
		{"multi-audio remux uses decision bitrate not container aggregate", core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 40000}, core.DecideOptions{DirectStream: true, MaxBitrateKbps: 38000},
			core.Decision{Kind: core.DecisionRemux, VideoCopy: true, BitrateKbps: 30640},
			core.MediaInfo{BitrateKbps: 50000, Streams: info.Streams}, false},
		{"missing container bitrate falls back to file size and duration", unlimited, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 4000}, directPlay,
			core.MediaInfo{Size: 9_000_000_000, Duration: 2 * time.Hour, Streams: info.Streams}, true},
		{"unlimited to high bitrate cap above source", unlimited, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 20000}, directStream, info, false},
		{"height below copied source", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 259800, MaxHeight: 720}, directStream, info, true},
		{"height above copied source", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 259800, MaxHeight: 1080}, directStream, info, false},
		{"height below encode", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 259800, MaxHeight: 480}, encoded, info, true},
		{"height above encode", both, core.DecideOptions{DirectPlay: true, DirectStream: true, MaxBitrateKbps: 259800, MaxHeight: 720}, encoded, info, false},
		{"unchanged", both, both, directStream, info, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := narrowsStartedDelivery(tt.prev, tt.next, tt.d, tt.info); got != tt.want {
				t.Fatalf("narrowsStartedDelivery = %v, want %v", got, tt.want)
			}
		})
	}
}
