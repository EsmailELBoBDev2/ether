package catalog

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestScopedTitleSearchTakesWindowFromLibraryMembers(t *testing.T) {
	c := newChunkTestCatalog(t)
	ctx := core.WithSearchLocalOnly(core.WithExplicitSearch(t.Context()))
	t.Cleanup(c.Close)
	released := time.Date(2012, 1, 1, 0, 0, 0, 0, time.UTC)
	member := core.MovieKey(50)
	var titles []core.Title
	for id := int64(1); id <= 50; id++ {
		titles = append(titles, core.Title{
			Key: core.MovieKey(id), Type: core.TypeMovie, Title: "American Addict",
			Year: 2012, Released: released, Popularity: float64(50 - id),
		})
	}
	if err := c.upsertMany(ctx, titles, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	source := core.LocalCatalogueSource(37)
	if _, err := c.db.ExecContext(ctx, "INSERT INTO libraries_catalogue_members(source_id,key) VALUES (?,?)", source, member); err != nil {
		t.Fatal(err)
	}
	if err := c.PrepareSearch(ctx); err != nil {
		t.Fatal(err)
	}
	types := []core.MediaType{core.TypeMovie}
	filter := core.Filter{CatalogueSources: []string{source}}
	scope := core.WithLibraryVisibilityScope(ctx, filter)
	unscoped, err := c.Search(ctx, "American Addict", types, 1)
	if err != nil || len(unscoped) != 1 || unscoped[0].Key == member {
		t.Fatalf("global search should choose a more popular title: %v, %v", unscoped, err)
	}
	for _, query := range []string{"American Addict", "American Add", "Am", "American Addict (2012)"} {
		t.Run(query, func(t *testing.T) {
			keys, err := c.scopedSearchTitleKeys(ctx, filter, core.TypeMovie, query, 0, 1, true, nil)
			if err != nil || len(keys) != 1 || keys[0] != member {
				t.Fatalf("scoped SQL window = %v, %v, want %v", keys, err, member)
			}
			items, err := c.Search(scope, query, types, 1)
			if err != nil || len(items) != 1 || items[0].Key != member {
				t.Fatalf("scoped search = %v, %v, want %v", items, err, member)
			}
		})
	}
}

func TestScopedCatalogueWindowChecksLiteralMatches(t *testing.T) {
	c := newChunkTestCatalog(t)
	t.Cleanup(c.Close)
	ctx := t.Context()
	member, outside := core.MovieKey(1), core.MovieKey(2)
	released := time.Date(2012, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := c.upsertMany(ctx, []core.Title{
		{Key: member, Type: core.TypeMovie, Title: "American Addict", Year: 2012, Released: released},
		{Key: outside, Type: core.TypeMovie, Title: "American Addict", Year: 2012, Released: released, Popularity: 100},
	}, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	source := core.LocalCatalogueSource(37)
	if _, err := c.db.ExecContext(ctx, "INSERT INTO libraries_catalogue_members(source_id,key) VALUES (?,?)", source, member); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.ExecContext(ctx, "INSERT INTO catalog_alt_titles(key,title) VALUES (?,?)", member, "'Tis the Season for Love"); err != nil {
		t.Fatal(err)
	}
	scope := core.Filter{CatalogueSources: []string{source}}
	for _, query := range []string{"American Addict", "American Addict (2012)", "'Tis the Season for Love"} {
		t.Run(query, func(t *testing.T) {
			keys, capped, err := c.queryScopedTitleKeys(ctx, scope, core.TypeMovie, query, 0, 1, true, nil, scopedMemberSource{}, 0)
			if capped || err != nil || len(keys) != 1 || keys[0] != member {
				t.Fatalf("catalogue window = %v, capped=%v, err=%v, want %v", keys, capped, err, member)
			}
		})
	}
}
