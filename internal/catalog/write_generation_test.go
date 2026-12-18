package catalog

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/core"
)

func TestCatalogueGenerationFollowsSharedWrites(t *testing.T) {
	hub := clusterbus.NewHub()
	peer := hub.Node("writer")
	reader := hub.Node("reader")
	connected := false
	c := &Catalog{}
	stop := c.FollowCatalogueChanges(reader, func() bool { return connected })
	defer stop()

	assertUncacheable := func() {
		t.Helper()
		before := c.ContentGeneration()
		if got := c.writeGen.Load(); got <= before {
			t.Fatalf("disconnected cache generation = %d, must advance beyond %d", got, before)
		}
	}
	assertUncacheable() // Start may return before LISTEN completes.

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
	assertUncacheable()
	hub.Resync("reader")
	duringReconnect := c.writeGen.Load()
	connected = true
	if got := c.writeGen.Load(); got <= duringReconnect || c.ContentGeneration() != got {
		t.Fatalf("reconnect generation = %d, want a stable stamp beyond %d", got, duringReconnect)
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
