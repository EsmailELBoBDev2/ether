package experience

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func TestTypeAheadReadsBoundedLocalCardPages(t *testing.T) {
	viewer := &core.User{ID: 1, IsOwner: true}
	vis := Visibility{SectionFor: func(core.MediaType) (int, bool) { return 1, true }}
	items := make([]core.Title, 25)
	for i := range items {
		items[i] = core.Title{Key: core.MovieKey(int64(i + 1)), Type: core.TypeMovie, Title: fmt.Sprintf("Spider-Man %02d", i)}
	}
	s := &Service{d: ServiceDeps{
		Protocol: "vela", Active: func(context.Context, int64) (*core.User, error) { return viewer, nil },
		Libraries: []Library{{ID: 1, Type: core.TypeMovie}}, Visibility: vis,
		Search: Search{
			Visibility: vis,
			Catalog: func(ctx context.Context, query string, _ []core.MediaType, limit int) ([]core.Title, error) {
				if !core.SearchLocalOnly(ctx) || !core.SearchSummaryFacts(ctx) {
					t.Fatal("type-ahead requested provider work or full titles")
				}
				if query == "S" && limit != 5*frontend.TypeAheadMaxCards {
					t.Fatalf("short type-ahead candidate window = %d", limit)
				}
				return slices.Clone(items), nil
			},
		},
	}}
	page, err := s.SearchTypeAhead(t.Context(), viewer, core.Device{}, "S", frontend.ItemQuery{Limit: 50})
	if err != nil || len(page.Page.Items) != 12 || page.Continuation != frontend.ContinuationMore {
		t.Fatalf("first type-ahead page = %+v, %v", page, err)
	}
	next, err := s.SearchTypeAhead(t.Context(), viewer, core.Device{}, "Spider", frontend.ItemQuery{Offset: 12})
	if err != nil || len(next.Page.Items) != 12 || next.Page.Items[0].Key != items[12].Key {
		t.Fatalf("second type-ahead page = %+v, %v", next, err)
	}
}
