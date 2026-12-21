package frontend

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestPickAudioPrefersTitledRegionalFrench(t *testing.T) {
	info := core.MediaInfo{Streams: []core.StreamInfo{
		{Type: "video"},
		{Type: "audio", Language: "fre", Title: "VFQ"},
		{Type: "audio", Language: "fre", Title: "VFI"},
		{Type: "audio", Language: "fre", Title: "VFF"},
		{Type: "audio", Language: "eng", Title: "VO"},
	}}
	if got := PickAudio(info, []string{"fr-FR"}); got != 3 {
		t.Fatalf("fr-FR picked stream %d, want the VFF track (3)", got)
	}
	info.Streams = []core.StreamInfo{info.Streams[0], info.Streams[1], info.Streams[2], info.Streams[4]}
	if got := PickAudio(info, []string{"fr-FR"}); got != 2 {
		t.Fatalf("without VFF picked %d, want VFI (2) before VFQ", got)
	}
	if got := PickAudio(info, []string{"fr-CA"}); got != 1 {
		t.Fatalf("fr-CA picked %d, want VFQ (1)", got)
	}
}
