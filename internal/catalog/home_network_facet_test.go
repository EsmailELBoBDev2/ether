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
	item, err := c.HomeNetworkPresent(ctx, filter, "Harbor TV", nil)
	if err != nil || item.Key != 0 {
		t.Fatalf("fully hidden network: key=%s, err=%v", item.Key, err)
	}
}
