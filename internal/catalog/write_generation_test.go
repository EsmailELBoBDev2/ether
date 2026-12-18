package catalog

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/flight"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

func TestCatalogueGenerationFollowsSharedWrites(t *testing.T) {
	hub := clusterbus.NewHub()
	peer := hub.Node("writer")
	reader := hub.Node("reader")
	connected := false
	c := &Catalog{}
	stop := c.FollowCatalogueChanges(reader, func() bool { return connected })
	defer stop()

	hub.Resync("reader")
	connected = true
	before := c.ContentGeneration()
	if got := c.writeGen.Load(); got != before {
		t.Fatalf("connected generation = %d, want %d", got, before)
	}
	if err := peer.Publish(t.Context(), "catalog-tallies", nil); err != nil {
		t.Fatal(err)
	}
	after := c.ContentGeneration()
	if after <= before || c.writeGen.Load() != after || c.WriteGeneration() != after {
		t.Fatalf("peer commit did not advance the shared cache stamp from %d to %d", before, after)
	}

	connected = false
	if err := reader.Publish(t.Context(), clusterbus.TopicDisconnected, nil); err != nil {
		t.Fatal(err)
	}
	disconnected := c.writeGen.Load()
	if disconnected <= after || c.ContentGeneration() != disconnected {
		t.Fatalf("disconnect generation = %d, want a stable stamp beyond %d", disconnected, after)
	}
	hub.Resync("reader")
	connected = true
	if got := c.writeGen.Load(); got <= disconnected || c.ContentGeneration() != got {
		t.Fatalf("reconnect generation = %d, want a stable stamp beyond %d", got, disconnected)
	}
}

func TestDisconnectedCatalogueGenerationStaysStableDuringFlight(t *testing.T) {
	var g catalogueWriteGeneration
	var revision int64 = 7
	reads := 0
	readRevision := func() (int64, error) {
		reads++
		return revision, nil
	}
	ctx := reqmemo.With(t.Context())
	if err := g.refreshRevision(ctx, readRevision); err != nil {
		t.Fatal(err)
	}
	start := g.Load()
	var flights flight.Group[uint64, uint64]
	finish, err := flights.Do(ctx, start, func(ctx context.Context) (uint64, error) {
		revision++
		if err := g.refreshRevision(ctx, readRevision); err != nil {
			return 0, err
		}
		return g.Load(), nil
	})
	if err != nil || finish != start || reads != 1 {
		t.Fatalf("one flight saw generation %d then %d with %d revision reads (err %v)", start, finish, reads, err)
	}

	if err := g.refreshRevision(reqmemo.With(t.Context()), readRevision); err != nil {
		t.Fatal(err)
	}
	updated := g.Load()
	if updated <= start || reads != 2 {
		t.Fatalf("new request saw generation %d after %d and %d revision reads", updated, start, reads)
	}

	if err := g.refreshRevision(reqmemo.With(t.Context()), readRevision); err != nil {
		t.Fatal(err)
	}
	if got := g.Load(); got != updated {
		t.Fatalf("an unchanged revision changed generation from %d to %d", updated, got)
	}

	revision-- // A concurrent request sampled the earlier revision.
	if err := g.refreshRevision(reqmemo.With(t.Context()), readRevision); err != nil {
		t.Fatal(err)
	}
	if got := g.Load(); got != updated {
		t.Fatalf("an older revision changed generation from %d to %d", updated, got)
	}
}

func TestPageCursorGenerationWinsOverTTL(t *testing.T) {
	cur := cachedBrowse{
		page: core.Page{Items: []core.Title{{Key: core.MovieKey(1)}}},
		gen:  1, minute: 10, at: time.Now(),
	}
	if !pageCursorLive(cur, 1, 11) {
		t.Fatal("fresh cursor with the same generation should survive a minute boundary")
	}
	if pageCursorLive(cur, 2, 11) {
		t.Fatal("fresh cursor from the previous generation must expire")
	}
}
