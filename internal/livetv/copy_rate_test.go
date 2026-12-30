package livetv

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// picturesAt is a copied piece with one packet for each picture, ticks of the
// stream's 90 kHz clock apart. The times run in the order B pictures give them.
func picturesAt(first int, ticks float64, n int) []byte {
	var out []byte
	for i := range n {
		at := i ^ 1
		out = append(out, slateTS(uint64(90000+float64(first+at)*ticks))...)
	}
	return out
}

// A copied channel whose description names no frame rate is converted at the
// rate its own pictures have, not at 30.
func TestASteadyHandOffTakesTheRateOfTheCopiedPictures(t *testing.T) {
	s, direct := directHandoffSession(t)
	info := core.MediaInfo{Container: "mpegts", Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1280, Height: 720}, {Type: "audio", Codec: "ac3"}}}
	p := s.newRelayProducer(direct, info, core.ClientCaps{}, core.Decision{Container: transcode.ContainerMPEGTS, VideoCopy: true, AudioCopy: true}, 2*time.Second)
	for i := range 3 {
		p.tl.pending = append(p.tl.pending, &ownedSegment{ext: "ts", dur: 2 * time.Second, data: picturesAt(i*120, 1501.5, 120)})
	}
	ctx, cancel := context.WithCancel(direct.ctx)
	t.Cleanup(cancel)
	p.wantSteady(ctx, "format")
	var b *broadcast
	for until := time.Now().Add(20 * time.Second); b == nil && time.Now().Before(until); time.Sleep(100 * time.Microsecond) {
		b = s.broadcasts.running(broadcastKey{channelID: direct.info.Channel.ID})
	}
	if b == nil {
		t.Fatal("no Steady output started")
	}
	if b.format.FPSNum != 60000 || b.format.FPSDen != 1001 {
		t.Errorf("a copy of 59.94 pictures a second was handed off at %d/%d", b.format.FPSNum, b.format.FPSDen)
	}
}

func TestPictureRate(t *testing.T) {
	lost := append(picturesAt(0, 1501.5, 60), picturesAt(90, 1501.5, 60)...)
	for _, tc := range []struct {
		name  string
		piece []byte
		want  float64
	}{
		{"59.94", picturesAt(0, 1501.5, 120), 59.94},
		{"60", picturesAt(0, 1500, 120), 60},
		{"29.97", picturesAt(0, 3003, 60), 29.97},
		{"25", picturesAt(0, 3600, 50), 25},
		{"23.976", picturesAt(0, 3753.75, 48), 23.976},
		{"pictures lost in between", lost, 59.94},
		{"too few to tell", picturesAt(0, 1501.5, 20), 0},
		{"no transport stream", []byte(strings.Repeat("x", 4*tsPacket)), 0},
	} {
		if got := pictureRate([][]byte{tc.piece}); math.Abs(got-tc.want) > 0.005 {
			t.Errorf("%s: counted %.3f, want %.3f", tc.name, got, tc.want)
		}
	}
}
