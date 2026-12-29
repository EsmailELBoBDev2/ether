package playback

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestAheadStalledHeaderLeavesScrubAndCancellationFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, disk, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		defer close(disk)
		data := make([]byte, 4096)
		src := &heldReadSource{
			previewReadSource: &previewReadSource{Reader: bytes.NewReader(data)},
			here:              []mp4Range{{0, int64(len(data))}},
			reading: func(int64) {
				close(entered)
				<-disk
			},
		}
		m, g := &Manager{}, &generation{src: src}
		index := previewIndex{source: core.KeyframeIndexMKVCues, points: []IndexPoint{{Offset: int64(len(data))}}}
		go func() { defer close(done); _, _ = m.heldPreviewSetup(ctx, g, index) }()
		<-entered
		if g.preview.headMu.TryLock() {
			g.preview.headMu.Unlock()
		} else {
			t.Error("the stalled speculative header holds the lock an interactive scrub needs")
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("canceling the preview still waits for the disk")
		}
	})
}
