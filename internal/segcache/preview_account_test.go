package segcache

import (
	"errors"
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

func TestPreviewTemporaryDiskSpace(t *testing.T) {
	c := marginCacheT(t, true, 1000, 0)
	err := putPreviewThen(c, "film", 0, 10, func() {
		// The sample predates the temporary file. Eleven more bytes
		// would put the volume below its reserve.
		policy := roomPolicy{admission: true, disk: diskLimit{bytes: 20, valid: true}}
		if err := c.makeRoom(0, 0, 11, nil, policy); !errors.Is(err, ErrPoolFull) {
			t.Errorf("temporary file missing from disk admission: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
