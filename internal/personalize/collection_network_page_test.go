package personalize

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestNetworkPageLayoutRows(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	members := []core.Title{
		{
			Key:       101,
			Type:      core.TypeShow,
			Title:     "The Last of Us",
			Released:  now.AddDate(0, -2, 0),
			Rating:    8.6,
			VoteCount: 4000,
			Genres:    []string{"Drama", "Sci-Fi & Fantasy"},
		},
		{
			Key:       102,
			Type:      core.TypeShow,
			Title:     "The Wire",
			Released:  now.AddDate(-10, 0, 0),
			Rating:    9.3,
			VoteCount: 3000,
			Genres:    []string{"Drama", "Crime"},
		},
		{
			Key:       103,
			Type:      core.TypeShow,
			Title:     "Succession",
			Released:  now.AddDate(0, -4, 0),
			Rating:    8.8,
			VoteCount: 2500,
			Genres:    []string{"Drama"},
		},
		{
			Key:       104,
			Type:      core.TypeShow,
			Title:     "The Jinx",
			Released:  now.AddDate(-3, 0, 0),
			Rating:    8.2,
			VoteCount: 900,
			Genres:    []string{"Documentary", "Crime"},
		},
		{
			Key:       105,
			Type:      core.TypeShow,
			Title:     "Hacks",
			Released:  now.AddDate(0, -6, 0),
			Rating:    6.4,
			VoteCount: 20,
			Genres:    []string{"Comedy"},
		},
	}

	eng := &Engine{loc: time.UTC}
	rows := eng.CollectionRows(context.Background(), networkPageLayout("HBO Max"), now, members, nil)

	got := make(map[string]core.HomeRow, len(rows))
	for _, r := range rows {
		got[r.HubID] = r
	}
	if got["network-trending"].Title != "Trending on HBO Max" || len(got["network-trending"].Items) != 5 {
		t.Fatalf("unexpected trending row: %+v", got["network-trending"])
	}
	for _, id := range []string{"network-trending", "network-latest", "network-acclaimed", "network-drama"} {
		if got[id].Hub.TitleMessage == nil {
			t.Fatalf("expected TitleMessage on built-in row %s", id)
		}
	}
	if len(got["network-latest"].Items) != 3 {
		t.Fatalf("expected 3 recent shows in network-latest, got %d", len(got["network-latest"].Items))
	}
	if len(got["network-acclaimed"].Items) != 4 {
		t.Fatalf("expected 4 acclaimed shows in network-acclaimed, got %d", len(got["network-acclaimed"].Items))
	}
	if len(got["network-drama"].Items) != 3 {
		t.Fatalf("expected 3 drama shows in network-drama, got %d", len(got["network-drama"].Items))
	}
	for _, sparse := range []string{"network-docs", "network-comedy", "network-scifi", "network-crime"} {
		if _, exists := got[sparse]; exists {
			t.Fatalf("expected sparse network row %s (< %d items) to be omitted", sparse, networkMinRowItems)
		}
	}

	// A small network only gets the trending row instead of repeating itself.
	small := eng.CollectionRows(context.Background(), networkPageLayout("Tiny TV"), now, members[:2], nil)
	if len(small) != 1 || small[0].HubID != "network-trending" {
		t.Fatalf("expected only network-trending for small network, got %+v", small)
	}

	// Custom collection pages keep single-item rows and literal names.
	custom := eng.CollectionRows(context.Background(), &core.CollectionPageLayout{Rows: []core.CollectionPageRow{
		{ID: "custom-comedy", Name: "Comedy", Source: core.RowSource{Kind: collectionGenre, Params: map[string]string{"genre": "Comedy", "media": "all"}}},
	}}, now, members, nil)
	if len(custom) != 1 || custom[0].Hub.TitleMessage != nil {
		t.Fatalf("expected custom collection row to preserve single item and literal name without TitleMessage, got %+v", custom)
	}
}
