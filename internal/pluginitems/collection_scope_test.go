package pluginitems

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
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
	refs := []core.ItemRef{core.NewItemRef(plugin, "book", "dune")}
	if store.DialectOf(db) == store.SQLite {
		q := BrowseQuery{LibraryID: 10, MemberRefs: refs, AnyLevel: true}
		plan, err := s.buildBrowsePlan(ctx, q, "", "", "sort_title", "text", false, false, 1, browseTallyInfo{})
		if err != nil {
			t.Fatal(err)
		}
		sql, args := plan.pageSQLAndArgs(false, "i.item_ref", plan.baseWhere, plan.baseArgs, "i.sort_title", 2)
		detail := explainPlanText(t, db, "EXPLAIN QUERY PLAN "+sql, args...)
		if !strings.Contains(detail, "SEARCH i USING INDEX sqlite_autoindex_plugin_items_1 (item_ref=?)") {
			t.Fatalf("collection browse did not seek by member ref:\n%s", detail)
		}
		t.Logf("collection browse plan:\n%s", detail)
	}

	browse, err := s.Browse(ctx, BrowseQuery{LibraryID: 10, MemberRefs: refs, AnyLevel: true})
	if err != nil || browse.Total != 1 || len(browse.Items) != 1 || browse.Items[0].ID != "dune" {
		t.Fatalf("browse = %+v, err = %v", browse, err)
	}
	search, err := s.Search(ctx, SearchQuery{LibraryID: 10, MemberRefs: refs, Query: "Dune"})
	if err != nil || search.Total != 1 || len(search.Items) != 1 || search.Items[0].ID != "dune" {
		t.Fatalf("search = %+v, err = %v", search, err)
	}
}

func TestIndexedCollectionPagesAndPlaylistGrants(t *testing.T) {
	ctx := t.Context()
	s, db := openTestService(t, Options{})
	const plugin, disc, child = "community.books", "album", "chapter"
	decl := sampleBookDecl()
	decl.Browse.Sorts = append(decl.Browse.Sorts, "field:pages")
	if _, err := s.UpsertKind(ctx, plugin, 10, decl, false); err != nil {
		t.Fatal(err)
	}
	items := []core.KindItem{
		{ID: disc, Level: "series", Title: "The Dune Series", Fields: map[string]json.RawMessage{"pages": rawJSON(t, 3)}},
		{ID: child, ParentID: disc, Level: "book", Title: "Dune Chapter"},
		{ID: "elsewhere", Level: "series", Title: "Dune Elsewhere", Fields: map[string]json.RawMessage{"pages": rawJSON(t, 11)}},
	}
	if _, err := s.UpsertItems(ctx, plugin, "book", items); err != nil {
		t.Fatal(err)
	}
	ref := func(id string) core.ItemRef { return core.NewItemRef(plugin, "book", id) }
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.ReplaceCollectionItemsTx(ctx, tx, 7, []core.ItemRef{ref(disc), ref("elsewhere")}); err != nil {
		t.Fatal(err)
	}
	list := ref("playlist")
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_item_members(item_ref,position,member_ref) VALUES(?,?,?),(?,?,?),(?,?,?)`,
		list, 5, ref(child), list, 5000, ref("elsewhere"), list, 9999, ref("outside")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	q := BrowseQuery{LibraryID: 10, CollectionID: 7, AnyLevel: true, Limit: 1}
	plan, err := s.buildBrowsePlan(ctx, q, "", "", "sort_title", "str", false, false, 1, browseTallyInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if store.DialectOf(db) == store.SQLite {
		sql, args := plan.pageSQLAndArgs(false, "i.item_ref", plan.baseWhere, plan.baseArgs, browseOrderBy("sort_title", false), 2)
		detail := explainPlanText(t, db, "EXPLAIN QUERY PLAN "+sql, args...)
		if !strings.Contains(detail, "plugin_collection_sort_title_asc") || strings.Contains(detail, "TEMP B-TREE") {
			t.Fatalf("collection page must use the member order:\n%s", detail)
		}
		t.Logf("member page plan:\n%s", detail)
	}
	first, err := s.Browse(ctx, q)
	if err != nil || first.Total != 2 || len(first.Items) != 1 || first.Items[0].ID != "elsewhere" || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	q.Cursor = first.NextCursor
	next, err := s.Browse(ctx, q)
	if err != nil || next.Total != 2 || len(next.Items) != 1 || next.Items[0].ID != disc || next.NextCursor != "" {
		t.Fatalf("next page = %+v, %v", next, err)
	}
	search, err := s.Search(ctx, SearchQuery{LibraryID: 10, CollectionID: 7, Query: "Dune"})
	if err != nil || search.Total != 2 || len(search.Items) != 2 {
		t.Fatalf("search = %+v, %v", search, err)
	}
	grants := []PlaylistGrant{{CollectionID: 7}}
	members, positions, nextPosition, err := s.GrantedPlaylistPage(ctx, BrowseQuery{LibraryID: 10, AnyLevel: true}, list, grants, -1, 1, 0)
	if err != nil || len(members) != 1 || members[0].ID != child || positions[0] != 5 || nextPosition != 5 {
		t.Fatalf("first playlist page = %+v, %v, %v, %v", members, positions, nextPosition, err)
	}
	members, positions, nextPosition, err = s.GrantedPlaylistPage(ctx, BrowseQuery{LibraryID: 10, AnyLevel: true}, list, grants, positions[0], 1, 0)
	if err != nil || len(members) != 1 || members[0].ID != "elsewhere" || positions[0] != 5000 || nextPosition != -1 {
		t.Fatalf("next playlist page = %+v, %v, %v, %v", members, positions, nextPosition, err)
	}

	field := q
	field.Cursor, field.Sort = "", "field:pages:asc"
	fieldPage, err := s.Browse(ctx, field)
	if err != nil || len(fieldPage.Items) != 1 || fieldPage.Items[0].ID != disc {
		t.Fatalf("field page = %+v, %v", fieldPage, err)
	}

	members, positions, nextPosition, err = s.GrantedPlaylistPage(ctx, BrowseQuery{LibraryID: 10, AnyLevel: true}, list, grants, -1, 10, 500)
	if err != nil || len(members) != 1 || positions[0] != 5 || nextPosition != 499 {
		t.Fatalf("bounded playlist = %v, %v, %v, %v", members, positions, nextPosition, err)
	}

	items[0].Title = "Aardvark"
	items[0].Fields["pages"] = rawJSON(t, 20)
	if _, err := s.UpsertItems(ctx, plugin, "book", items[:1]); err != nil {
		t.Fatal(err)
	}
	q.Cursor = ""
	renamed, err := s.Browse(ctx, q)
	if err != nil || renamed.Total != 2 || len(renamed.Items) != 1 || renamed.Items[0].ID != disc {
		t.Fatalf("renamed first page = %+v, %v", renamed, err)
	}
	fieldPage, err = s.Browse(ctx, field)
	if err != nil || len(fieldPage.Items) != 1 || fieldPage.Items[0].ID != "elsewhere" {
		t.Fatalf("updated field page = %+v, %v", fieldPage, err)
	}

}

func TestCollectionDeepOffsetUsesAnchors(t *testing.T) {
	ctx := t.Context()
	s, db := openTestService(t, Options{})
	const plugin = "community.books"
	if _, err := s.UpsertKind(ctx, plugin, 10, sampleBookDecl(), false); err != nil {
		t.Fatal(err)
	}
	items := make([]core.KindItem, 800)
	refs := make([]core.ItemRef, len(items))
	for n := range items {
		id := fmt.Sprintf("row-%03d", n)
		items[n] = core.KindItem{ID: id, Title: id, Level: "series", Year: 2000}
		refs[n] = core.NewItemRef(plugin, "book", id)
	}
	if _, err := s.UpsertItems(ctx, plugin, "book", items); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.ReplaceCollectionItemsTx(ctx, tx, 13, refs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ sort, want string }{{"title", "row-700"}, {"year:desc", "row-099"}} {
		q := BrowseQuery{LibraryID: 10, CollectionID: 13, CollectionOffset: 700, Level: "series", Limit: 1, Sort: tc.sort}
		cursor, skipped, ok, err := s.SkipBrowse(ctx, q, 700)
		if err != nil || !ok || skipped != 700 || cursor == "" {
			t.Fatalf("%s seek = %q %d %v %v", tc.sort, cursor, skipped, ok, err)
		}
		q.Cursor = cursor
		page, err := s.Browse(ctx, q)
		if err != nil || page.Total != len(items) || len(page.Items) != 1 || page.Items[0].ID != tc.want {
			t.Fatalf("%s page = %+v, %v", tc.sort, page, err)
		}
	}
}
