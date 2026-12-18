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

	type result struct {
		lease string
		err   error
	}
	results := make(chan result, len(nodes))
	start := make(chan struct{})
	for _, c := range nodes {
		go func() {
			<-start
			lease, _, _, err := c.shared.claimSMBSegment(60, 0, diskLimit{bytes: 100, valid: true})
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
