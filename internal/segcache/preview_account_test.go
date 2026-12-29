package segcache

import (
	"testing"
	"testing/synctest"
)

func TestPreviewWakesDueSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := marginCacheT(t, false, 1000, 0)
		c.SetDiskUsage(func() (int64, int64, error) { return 2000, 1500, nil })
		synctest.Wait()
		before := c.evictReq.Load()
		whileRenaming(t, c, func() {
			c.mu.Lock()
			c.floorAtNs -= int64(floorStatEvery)
			c.mu.Unlock()
		})
		if err := putPreview(c, "film", 0, 10); err != nil || c.evictReq.Load() == before {
			t.Fatalf("no sweep for stale floor: %v", err)
		}
	})
}
