package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/segcache"
)

func TestDiskProblemsSeparateReclaimableCacheAndDataPressure(t *testing.T) {
	a, _ := newSystemEventsTestApp(t)
	a.opts.DataDir = t.TempDir()
	cache, err := segcache.Open(filepath.Join(a.opts.DataDir, "cache"), 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	if err := cache.Put("release", 0, make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	a.cache = cache
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.RunAccounting(ctx)
	}()
	defer func() { cancel(); <-done }()

	deadline := time.After(2 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := cache.SegmentDiskSpace(false); err == nil {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("segment accounting did not finish")
		}
	}

	h := a.ensureSystemEvents()
	free := int64(150)
	var offline bool
	h.diskFunc = func(string) (int64, int64, error) {
		if offline {
			return 0, 0, errors.New("volume unavailable")
		}
		return 4000, free, nil
	}
	check := func(low, protected bool) {
		t.Helper()
		a.checkDiskSpace()
		if h.diskLow["data"] != low || h.diskProtected["data"] != protected || h.diskLow["cache"] {
			t.Fatalf("disk problems = %v, protected = %v, want one data state low=%t protected=%t", h.diskLow, h.diskProtected, low, protected)
		}
	}
	check(false, false)
	if err := cache.Pin("release", "owner"); err != nil {
		t.Fatal(err)
	}
	check(true, true)
	cache.SetBudget(90)
	free = 300
	check(false, false) // Protected bytes alone may exceed the budget.
	free = 50
	check(true, false)
	free = 210 // Above the 200-byte floor, within the recovery margin.
	check(true, false)
	offline = true
	check(false, false) // Volume reachability has its own Problem.
}
