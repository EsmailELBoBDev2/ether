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
	ctx := t.Context()
	db := store.OpenTest(t)
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var excluded []core.RatingKey
	for i := 1; i <= networkFacetProbeSize+1; i++ {
		key := core.ShowKey(int64(i))
		library := 8
		if i <= networkFacetProbeSize {
			library = 9
			excluded = append(excluded, key)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_titles(key,type,title,sort_title,browsable,detail,released_ts,manual_type,manual_library) VALUES(?,'show','Fixture','Fixture',1,1,100,'show',?)", key, library); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO catalog_studios(key,studio) VALUES(?,'Harbor TV')", key); err != nil {
			t.Fatal(err)
		}
	}
	filter := core.Filter{Type: core.TypeShow, LocalOnly: true, ManualLibraryID: 8, ExcludeKeys: excluded}
	proofs, err := c.HomeNetworkPresence(ctx, []core.Filter{filter}, []string{"harbor tv", "summit channel"}, nil)
	if want := core.ShowKey(networkFacetProbeSize + 1); err != nil || len(proofs) != 1 || proofs["harbor tv"] != want {
		t.Fatalf("scoped proofs = %v, want harbor tv=%s, err=%v", proofs, want, err)
	}
}
