package transcode

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// Two guide previews starting at once with two encoders free: one gets its 4K
// picture, and the last encoder stays free for a movie.
func TestSpareEncoderIsClaimedOnce(t *testing.T) {
	m, _, _ := ledgerManager(32)
	m.cfg.MaxTranscodes = 4
	for range 2 {
		if _, _, _, err := m.acquirePrioritySlotForGroup(t.Context(), SlotViewer, false, ""); err != nil {
			t.Fatal(err)
		}
	}
	var got atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, _, _, err := m.acquireChannelSlot(t.Context(), EncoderRequest{KeepOneFree: true})
			switch {
			case err == nil:
				got.Add(1)
			case !errors.Is(err, ErrTooManyTranscodes):
				t.Errorf("refused with %v", err)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 || m.EncodingCount() != 3 {
		t.Fatalf("%d previews started, %d encoders in use", got.Load(), m.EncodingCount())
	}
	if _, _, _, err := m.acquirePrioritySlotForGroup(t.Context(), SlotViewer, false, ""); err != nil {
		t.Fatalf("a movie did not get the last encoder: %v", err)
	}
}
