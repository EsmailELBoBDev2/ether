package catalog

import (
	"slices"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestHomeNetworkFacetVisibilityAndRanking(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		key          core.RatingKey
		studio       string
		pop, release int
	}{
		{core.ShowKey(1), "Harbor TV", 10, 100},
		{core.ShowKey(2), "HARBOR TV", 10, 200},
		{core.ShowKey(3), "Harbor TV", 90, 200},
		{core.ShowKey(4), "Harbor TV Extra", 100, 200},
		{core.MovieKey(5), "Harbor TV", 100, 200},
	} {
		typ := core.TypeShow
		if fixture.key.Kind() == core.KindMovie {
			typ = core.TypeMovie
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,popularity,released_ts)
			VALUES(?,?,'Fixture','Fixture',1,1,?,?)`, fixture.key, typ, fixture.pop, fixture.release); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO catalog_studios(key,studio) VALUES(?,?)`, fixture.key, fixture.studio); err != nil {
			t.Fatal(err)
		}
	}
	filter := core.Filter{Type: core.TypeShow, LocalOnly: true, ExcludeKeys: []core.RatingKey{core.ShowKey(3)}}
	for _, ready := range []bool{false, true} {
		c.rankReady.Store(ready)
		items, err := c.HomeNetworkFacet(ctx, filter, "Harbor TV", 20)
		if err != nil {
			t.Fatal(err)
		}
		var keys []core.RatingKey
		for _, item := range items {
			keys = append(keys, item.Key)
		}
		if !slices.Equal(keys, []core.RatingKey{core.ShowKey(2), core.ShowKey(1)}) {
			t.Fatalf("rank snapshot ready=%t: returned %v", ready, keys)
		}
	}
	filter.ExcludeKeys = append(filter.ExcludeKeys, core.ShowKey(1), core.ShowKey(2))
	proofs, err := c.HomeNetworkPresence(ctx, []core.Filter{filter}, []string{"harbor tv", "harbor tv extra"}, nil)
	if err != nil || proofs["harbor tv"] != 0 || proofs["harbor tv extra"] != core.ShowKey(4) {
		t.Fatalf("batch presence = %v, err = %v", proofs, err)
	}
}

func TestHomeNetworkPresenceFindsNarrowLibraryOutsideFacetWindow(t *testing.T) {
	const largeFacet = 2000
	ctx := t.Context()
	db := store.OpenTest(t)
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= largeFacet+1; i++ {
		key := core.ShowKey(int64(i))
		rating := 1
		if i <= largeFacet {
			rating = 4
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,released_ts,content_rating_rank) VALUES(?,'show','Fixture','Fixture',1,1,100,?)", key, rating); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_studios(key,studio) VALUES(?,'Harbor TV')", key); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO network_index_links(key,scope) VALUES(?,'source:fixture')", key); err != nil {
			t.Fatal(err)
		}
		if i <= largeFacet {
			key = core.ShowKey(int64(largeFacet + 1 + i))
			if _, err := db.ExecContext(ctx, "INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,released_ts,content_rating_rank) VALUES(?,'show','Other fixture','Other fixture',1,1,100,1)", key); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO network_index_links(key,scope) VALUES(?,'source:narrow')", key); err != nil {
			t.Fatal(err)
		}
	}
	for _, filter := range []core.Filter{
		{Type: core.TypeShow, LocalOnly: true, MaxContentRating: "TV-Y"},
		{Type: core.TypeShow, LocalOnly: true, MaxContentRating: "TV-PG", CatalogueSources: []string{"fixture"}},
		{Type: core.TypeShow, LocalOnly: true, CatalogueSources: []string{"narrow"}},
	} {
		want := core.ShowKey(largeFacet + 1)
		proofs, err := c.HomeNetworkPresence(ctx, []core.Filter{filter}, []string{"harbor tv", "summit channel"}, nil)
		if err != nil || len(proofs) != 1 || proofs["harbor tv"] != want {
			t.Fatalf("scoped proofs = %v, want harbor tv=%s, err=%v", proofs, want, err)
		}
		titles, err := c.HomeNetworkFacet(ctx, filter, "Harbor TV", 10)
		if err != nil || len(titles) != 1 || titles[0].Key != want {
			t.Fatalf("scoped page = %v, want harbor tv=%s, err=%v", titles, want, err)
		}
	}
}

func TestHomeNetworkRuleLibraryUsesSameBoundedWindowForCardAndPage(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= networkRuleWindow+1; i++ {
		key := core.ShowKey(int64(i))
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,released_ts) VALUES(?,'show','Fixture','Fixture',1,1,100)", key); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_studios(key,studio) VALUES(?,'Harbor TV')", key); err != nil {
			t.Fatal(err)
		}
	}
	filter := core.Filter{Type: core.TypeShow, LocalOnly: true, ExtraFallback: "hide",
		ExtraRules: []core.LibraryExclusion{{Action: "show", MediaType: "show", Match: "all",
			Rules: []core.CollectionRule{{Field: "genre", Op: "is", Value: []byte(`"Animation"`)}}}}}
	setGenre := func(key core.RatingKey) {
		t.Helper()
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_genres(key,genre) VALUES(?,'Animation')", key); err != nil {
			t.Fatal(err)
		}
	}
	setGenre(core.ShowKey(networkRuleWindow + 1))
	for _, want := range []core.RatingKey{0, core.ShowKey(1)} {
		if want != 0 {
			setGenre(want)
		}
		proofs, err := c.HomeNetworkPresence(ctx, []core.Filter{filter}, []string{"harbor tv"}, nil)
		if err != nil || proofs["harbor tv"] != want {
			t.Fatalf("rule library proof=%v, want %s, err=%v", proofs, want, err)
		}
		titles, err := c.HomeNetworkFacet(ctx, filter, "Harbor TV", 10)
		if err != nil {
			t.Fatal(err)
		}
		var first core.RatingKey
		if len(titles) > 0 {
			first = titles[0].Key
		}
		if first != want || len(titles) > 1 {
			t.Fatalf("rule library page=%v, want %s", titles, want)
		}
	}
}
