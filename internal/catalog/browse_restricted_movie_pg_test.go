package catalog_test

import (
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPostgresRestrictedMovieBrowseLabelPaging(t *testing.T) {
	ctx := t.Context()
	db := openCollectionLibraryCatalogDB(t)
	if store.DialectOf(db) != store.Postgres {
		t.Skip("PostgreSQL restricted movie browse")
	}
	c, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	now := time.Unix(1_800_000_000, 0)
	c.SetNow(func() time.Time { return now })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	const label = "Featured Clips"
	const tag = "featured clips"
	named, tagged, member, unnamed := core.MovieKey(1), core.MovieKey(2), core.MovieKey(3), core.MovieKey(4)
	released := now.AddDate(-1, 0, 0)
	for _, movie := range []struct {
		key        core.RatingKey
		collection string
		rating     string
		release    time.Time
		popularity int
	}{
		{named, "  FEATURED CLIPS  ", "PG", released, 10},
		{tagged, "Other", "PG", released, 20},
		{member, "Other", "G", released, 10},
		{unnamed, "   ", "PG", released, 30},
		{core.MovieKey(5), label, "R", released, 40},
		{core.MovieKey(6), label, "PG", now.Add(time.Hour), 40},
		{core.MovieKey(7), label, "PG", released, 40},    // Excluded by key.
		{core.MovieKey(8), "Other", "PG", released, 40},  // Private collection.
		{core.MovieKey(9), "Hidden", "PG", released, 40}, // Denied despite its owner tag.
	} {
		exec(`INSERT INTO catalog_titles(key,type,title,collection_name,content_rating,content_rating_rank,
			browsable,release_known,released_ts,popularity) VALUES (?,'movie','Movie',?,?,?,1,1,?,?)`,
			movie.key, movie.collection, movie.rating, int(contentrating.EnforceLevelOf(movie.rating)), movie.release.Unix(), movie.popularity)
	}
	exec(`INSERT INTO collections_specs(id,spec_json,owner_user_id) VALUES
		(71,'{"name":" Featured Clips "}',0),(72,'{"name":"Featured Clips"}',42)`)
	exec(`INSERT INTO collections_members(spec_id,pos,key) VALUES (71,0,?),(71,1,?),(72,0,?)`, named, member, core.MovieKey(8))
	exec(`INSERT INTO catalog_owner_tags(key,tag) VALUES (?,?),(?,?),(?,?)`, tagged, tag, core.MovieKey(9), tag, core.PluginKeyOffset+1, tag)
	exec(`INSERT INTO catalog_genres(key,genre) VALUES (?,'Action'),(?,'Action')`, named, core.MovieKey(7))

	// Use the same uncounted, default-order catalogue page as Stremio.
	q := core.BrowseQuery{Filter: core.Filter{
		Type: core.TypeMovie, MaxContentRating: "PG", ExcludeContentRatings: []string{"NC-17"},
		IncludeCollectionNames: []string{label}, ExcludeCollectionNames: []string{"Hidden"},
		ExcludeKeys: []core.RatingKey{core.MovieKey(7)},
	}, ListPolicyFacts: true, NoTotal: true, Limit: 2}
	check := func(offset int, want ...core.RatingKey) {
		t.Helper()
		q.Offset = offset
		page, err := c.Browse(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]core.RatingKey, len(page.Items))
		for i, item := range page.Items {
			got[i] = item.Key
		}
		if !slices.Equal(got, want) || page.TotalExact || page.Total != offset+len(want) {
			t.Fatalf("offset %d: keys %v, total %d (exact %t), want %v and observed total %d",
				offset, got, page.Total, page.TotalExact, want, offset+len(want))
		}
	}
	check(0, tagged, named)
	check(2, member)
	check(3)
	check(1000)
	check(10000)
	q.Filter.Genres = []string{"Action"}
	check(0, named)
	check(1000)
	q.Filter.Genres = nil

	if err := c.SetTitleTags(ctx, tagged, nil); err != nil {
		t.Fatal(err)
	}
	check(0, named, member)
	exec(`UPDATE collections_members SET shared=0 WHERE spec_id=71 AND key=?`, member)
	check(0, named)
	if err := c.SetTitleTags(ctx, core.MovieKey(9), nil); err != nil {
		t.Fatal(err)
	}
	check(0, named) // The tag outside this movie library still suppresses the unnamed fallback.
	exec(`DELETE FROM catalog_owner_tags WHERE key=? AND tag=?`, core.PluginKeyOffset+1, tag)
	check(0, unnamed, named)
}
