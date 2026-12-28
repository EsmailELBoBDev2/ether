package adapters_test

import (
	"context"
	"math"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins"
)

func TestPassingRelatedPluginErrorIsNotAMiss(t *testing.T) {
	ctx := context.Background()
	h, id := seedRelatedMusicHarness(t)
	calls := 0
	h.rt.routes["/ether/v1/kinds/music/related"] = func(plugins.Request) (plugins.Response, error) {
		calls++
		if calls == 1 {
			return plugins.Response{Status: 503}, nil
		}
		return plugins.Response{Status: 200, Body: []byte(`{"items":[{"id":"ar-2","level":"artist","title":"Neighbour"}]}`)}, nil
	}
	artist, _, err := h.items.GetByRef(ctx, core.NewItemRef(id, "music", "ar-1"))
	if err != nil {
		t.Fatal(err)
	}
	ask := func() error { _, _, e := h.catalog.Related(ctx, artist.Key, "similar", 10, math.MaxInt64); return e }
	first := ask()
	if calls != 1 || first == nil {
		t.Fatalf("expected first call failure, got %v in %d calls", first, calls)
	}
	if second := ask(); calls == 1 {
		t.Fatalf("503 cached as missing: first %v, retry %v, calls %d", first, second, calls)
	}
}
