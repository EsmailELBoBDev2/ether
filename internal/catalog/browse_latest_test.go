package catalog_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPostgresScopedEmbyMovieLatestLiveLabels(t *testing.T) {
	ctx := t.Context()
	db := openCollectionLibraryCatalogDB(t)
	if store.DialectOf(db) != store.Postgres {
		t.Skip("PostgreSQL scoped Emby Latest")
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
	named, tagged, member := core.MovieKey(1), core.MovieKey(2), core.MovieKey(3)
	unnamed, watched := core.MovieKey(4), core.MovieKey(5)
	foreignManual, ownManual := core.MovieKey(6), core.MovieKey(7)
	neverReleased, future, mature := core.MovieKey(8), core.MovieKey(9), core.MovieKey(10)
	privateMember, denied := core.MovieKey(11), core.MovieKey(12)
	for _, movie := range []struct {
		key        core.RatingKey
		collection string
		rating     string
		released   int64
	}{
		{named, "  FEATURED CLIPS  ", "PG", now.Unix() - 10},
		{tagged, "Other", "PG", now.Unix() - 10},
		{member, "Other", "PG", now.Unix() - 20},
		{unnamed, "", "PG", now.Unix() - 1},
		{watched, label, "PG", now.Unix() - 1},
		{foreignManual, label, "PG", now.Unix() - 1},
		{ownManual, label, "PG", now.Unix() - 15},
		{neverReleased, label, "PG", 0},
		{future, label, "PG", now.Unix() + 1},
		{mature, label, "R", now.Unix() - 1},
		{privateMember, "Other", "PG", now.Unix() - 1},
		{denied, label, "PG", now.Unix() - 1},
	} {
		exec(`INSERT INTO catalog_titles(key,type,title,collection_name,content_rating,content_rating_rank,browsable,released_ts)
			VALUES (?,'movie','Movie',?,?,?,1,?)`, movie.key, movie.collection, movie.rating,
			int(contentrating.EnforceLevelOf(movie.rating)), movie.released)
	}
	exec(`UPDATE catalog_titles SET manual_type='movie',manual_library=? WHERE key=?`, core.LibraryMovies, ownManual)
	exec(`UPDATE catalog_titles SET manual_type='movie',manual_library=99 WHERE key=?`, foreignManual)
	exec(`INSERT INTO state_watch(user_id,rating_key,view_count) VALUES (2,?,1)`, watched)
	exec(`INSERT INTO catalog_owner_tags(key,tag) VALUES (?,'featured clips'),(?,'hidden')`, tagged, denied)
	exec(`INSERT INTO collections_specs(id,spec_json,owner_user_id) VALUES
		(71,'{"name":" Featured Clips "}',0),(72,'{"name":"Featured Clips"}',42)`)
	exec(`INSERT INTO collections_members(spec_id,pos,key) VALUES (71,0,?),(71,1,?),(71,2,?),(72,0,?)`,
		named, member, member, privateMember)

	unwatched := true
	query := core.BrowseQuery{Filter: core.Filter{
		Type: core.TypeMovie, KnownAddedDate: true, ManualLibraryID: core.LibraryMovies,
		MaxContentRating: "PG", IncludeCollectionNames: []string{label}, ExcludeCollectionNames: []string{"Hidden"},
		Group: &core.FilterGroup{UserID: 2, Unwatched: &unwatched},
	}, Sort: core.SortAdded, Desc: true, NoTotal: true, Limit: 2}
	check := func(ctx context.Context, offset int, want ...core.RatingKey) {
		t.Helper()
		query.Offset = offset
		measured, stats := store.WithQueryStats(ctx)
		page, err := c.Browse(measured, query)
		if err != nil {
			t.Fatal(err)
		}
		keys := make([]core.RatingKey, 0, len(page.Items))
		for _, title := range page.Items {
			keys = append(keys, title.Key)
		}
		if !slices.Equal(keys, want) || page.TotalExact || page.Total != offset+len(want) {
			t.Fatalf("offset %d: keys %v, total %d (exact %t), want %v and observed total %d",
				offset, keys, page.Total, page.TotalExact, want, offset+len(want))
		}
		var livePageReads int64
		for _, stmt := range stats.Statements() {
			if strings.Contains(stmt.SQL, "WITH allow_label_tags AS MATERIALIZED") {
				livePageReads += stmt.Count
			}
		}
		wantReads := int64(0)
		if core.ScopedEmbyLatest(ctx) {
			wantReads = 1
		}
		if livePageReads != wantReads {
			t.Fatalf("live-label page reads %d, want %d", livePageReads, wantReads)
		}
	}

	scoped := core.WithScopedEmbyLatest(ctx)
	check(ctx, 0, named, tagged)
	check(scoped, 0, named, tagged)
	check(scoped, 2, ownManual, member)
	check(scoped, 4)

	exec(`UPDATE collections_members SET shared=0 WHERE spec_id=71 AND key=?`, member)
	check(scoped, 2, ownManual)
	exec(`DELETE FROM catalog_owner_tags WHERE key=? AND tag='featured clips'`, tagged)
	check(scoped, 0, unnamed, named)
	check(scoped, 2, ownManual)
}
