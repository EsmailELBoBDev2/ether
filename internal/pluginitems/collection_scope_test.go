package pluginitems

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestCollectionScopeUsesSharedDurableItemRefs(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestService(t, Options{})
	const plugin = "community.books"
	if _, err := s.UpsertKind(ctx, plugin, 10, sampleBookDecl(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertItems(ctx, plugin, "book", []core.KindItem{
		{ID: "dune", Level: "series", Title: "Dune"},
		{ID: "dune-messiah", Level: "series", Title: "Dune Messiah"},
		{ID: "dune-children", Level: "series", Title: "Children of Dune"},
	}); err != nil {
		t.Fatal(err)
	}
	refs := []core.ItemRef{core.NewItemRef(plugin, "book", "dune")}
	browse, err := s.Browse(ctx, BrowseQuery{LibraryID: 10, MemberRefs: refs, AnyLevel: true})
	if err != nil || browse.Total != 1 || len(browse.Items) != 1 || browse.Items[0].ID != "dune" {
		t.Fatalf("browse = %+v, err = %v", browse, err)
	}
	search, err := s.Search(ctx, SearchQuery{LibraryID: 10, MemberRefs: refs, Query: "Dune"})
	if err != nil || search.Total != 1 || len(search.Items) != 1 || search.Items[0].ID != "dune" {
		t.Fatalf("search = %+v, err = %v", search, err)
	}
}
