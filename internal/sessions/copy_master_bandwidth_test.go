package sessions

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type copyLadderSession struct {
	fakeMediaSession
	base int
}

func (s *copyLadderSession) Rungs() []core.HLSRung {
	return []core.HLSRung{{ID: "base", VideoCopy: true, Bandwidth: s.base}}
}
func (s *copyLadderSession) ServeRungPlaylist(http.ResponseWriter, *http.Request, string)     {}
func (s *copyLadderSession) ServeRungSegment(http.ResponseWriter, *http.Request, string, int) {}

// A UHD Blu-ray remux (no keyframe index, PCM re-encoded to AAC) segments at
// up to ~97 Mbps against an 82.6 Mbps decision average. The single-variant
// master advertises the copy's peak, never the average AVPlayer rejects
// segments against (-12318).
func TestVelaCopyMasterAdvertisesCopyPeak(t *testing.T) {
	info := core.MediaInfo{
		Container: "mpegts", Duration: 8308 * time.Second, Size: 87989323776, BitrateKbps: 84727,
		Streams: []core.StreamInfo{
			{Index: 0, Type: "video", Codec: "hevc", Profile: "Main 10", Width: 3840, Height: 2160, BitDepth: 10, FrameRate: 24, ColorTransfer: "smpte2084", ColorPrimaries: "bt2020"},
			{Index: 2, Type: "audio", Codec: "pcm_bluray", Channels: 2, BitrateKbps: 2304, Default: true},
		},
	}
	dec := core.Decision{Kind: core.DecisionRemux, VideoCopy: true, AudioCodec: "aac", AudioStream: 2, BitrateKbps: 82615, Container: "fmp4"}
	pb := &fakePlayback{sessions: map[string]*core.PlaySession{"play-1": {ID: "play-1", Info: info}}}
	b := &Broker{deps: BrokerDeps{SurfacePolicy: testSessionPolicy, Playback: pb}, bindings: NewBindingTable[frontend.PlayIntent]()}
	b.bindings.Put(&Binding[frontend.PlayIntent]{ID: "sess1", Decision: dec})
	sess := &brokerSession{playID: "play-1", public: frontend.Session{ID: "sess1", Protocol: "vela"}}

	for _, tc := range []struct {
		hs   core.HLSSession
		want int
	}{
		{&fakeMediaSession{}, transcode.HLSCopyPeakKbps(info, 0) * 1000},
		{&copyLadderSession{base: 124274000}, 124274000},
	} {
		rec := httptest.NewRecorder()
		b.serveMaster(rec, httptest.NewRequest(http.MethodGet, "/sessions/media/sess1/grant1/master.m3u8", nil), sess, tc.hs)
		if want := fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%d,", tc.want); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) || tc.want <= 97_000_000 {
			t.Fatalf("%T master = (%d) %q, want %s", tc.hs, rec.Code, rec.Body.String(), want)
		}
	}
}
