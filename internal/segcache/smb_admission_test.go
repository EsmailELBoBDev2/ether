package segcache

import (
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestSMBFloorReservationIsSharedAcrossNodes(t *testing.T) {
	ctx := t.Context()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dir := t.TempDir()
	var nodes []*Cache
	for _, id := range []string{"first", "second"} {
		c, err := OpenShared(dir, 1000, db, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		nodes = append(nodes, c)
	}
	if _, err := db.ExecContext(ctx, `UPDATE segcache_pool SET disk_cap=100 WHERE id=1`); err != nil {
		t.Fatal(err)
	}

	type result struct {
		lease string
		err   error
	}
	results := make(chan result, len(nodes))
	start := make(chan struct{})
	for _, c := range nodes {
		go func() {
			<-start
			lease, _, _, err := c.shared.claimSMBSegment(60, 0)
			results <- result{lease, err}
		}()
	}
	close(start)
	var reserved int
	for range nodes {
		got := <-results
		switch {
		case got.err == nil && got.lease != "":
			reserved++
		case errors.Is(got.err, ErrPoolFull):
		default:
			t.Errorf("unexpected reservation result: %+v", got)
		}
	}
	if reserved != 1 {
		t.Fatalf("%d writes reserved 60 bytes each against a shared cap of 100", reserved)
	}
}

func TestAdmissionSpaceRefreshesOnlyAfterTrafficNearTheFloor(t *testing.T) {
	var meter admissionSpace
	probes := 0
	measure := func() (admissionLimit, int64, error) {
		probes++
		return admissionLimit{cap: 100, stride: 16}, 0, nil
	}
	for used := int64(4); used <= 92; used += 4 {
		if err := meter.refresh(4, measure); err != nil {
			t.Fatal(err)
		}
		if short := meter.shortfall(used); short != 0 {
			t.Fatalf("unexpected shortfall at %d: %d", used, short)
		}
		if used == 80 && probes != 1 {
			t.Fatalf("sampled %d times with ample headroom", probes)
		}
	}
	if probes != 2 {
		t.Fatalf("sampled %d times, want an initial sample and one near the floor", probes)
	}
}
