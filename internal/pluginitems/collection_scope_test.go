package pluginitems

import (
	"context"
	"testing"

	_ "github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/core"
)

func TestCollectionScopeUsesSharedDurableItemRefs(t *testing.T) {
	ctx := context.Background()
	s, db := openTestService(t, Options{})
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
	// The stored numeric key can be stale after a plugin re-sync.
	for pos, entry := range []struct {
		id     string
		shared int
	}{{"dune", 1}, {"dune-messiah", 0}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO collections_members
			(spec_id,pos,key,shared,plugin_id,kind_key,item_ref) VALUES (1,?,0,?,?,?,?)`,
			pos, entry.shared, plugin, "book", string(core.NewItemRef(plugin, "book", entry.id))); err != nil {
			t.Fatal(err)
		}
	}
	browse, err := s.Browse(ctx, BrowseQuery{LibraryID: 10, CollectionID: 1, AnyLevel: true})
	if err != nil || browse.Total != 1 || len(browse.Items) != 1 || browse.Items[0].ID != "dune" {
		t.Fatalf("browse = %+v, err = %v", browse, err)
	}
	search, err := s.Search(ctx, SearchQuery{LibraryID: 10, CollectionID: 1, Query: "Dune"})
	if err != nil || search.Total != 1 || len(search.Items) != 1 || search.Items[0].ID != "dune" {
		t.Fatalf("search = %+v, err = %v", search, err)
	}
}
