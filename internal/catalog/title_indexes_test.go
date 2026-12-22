package catalog

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// A query names a lost index again as soon as its repair has committed, and not
// before: the repair is only queued when RepairMissingIndexes returns.
func TestTitleIndexHintReturnsWithItsRepair(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	if store.DialectOf(c.db) != store.SQLite {
		t.Skip("PostgreSQL takes no hints")
	}
	if _, err := c.db.ExecContext(ctx, `DROP INDEX `+titleChildrenIndex); err != nil {
		t.Fatal(err)
	}
	// The next start finds it missing.
	c.titleIndexesMissing.Store(&map[string]bool{})
	if err := c.LoadTitleIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := store.RepairMissingIndexes(ctx, c.db, nil); err != nil || n == 0 {
		t.Fatalf("the repair queued %d indexes, %v", n, err)
	}
	if hint := c.indexedBy(titleChildrenIndex); hint != "" {
		t.Fatalf("a query names the index before it is there: %q", hint)
	}
	if err := store.DrainOnlineWork(ctx, c.db); err != nil {
		t.Fatal(err)
	}
	if hint := c.indexedBy(titleChildrenIndex); hint == "" {
		t.Fatal("no query names the index after its repair")
	}
}

// Until an upgrade has built the index that replaces them, the season counts
// name the previous release's indexes, and need no statistics to stay with the
// shows they were asked for. An index that goes meanwhile fails no request.
func TestSeasonCountsKeepTheOldIndexesDuringAnUpgrade(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	if store.DialectOf(c.db) != store.SQLite {
		t.Skip("PostgreSQL takes no hints")
	}
	const show = core.RatingKey(2000000000000001)
	if _, err := c.db.ExecContext(ctx, `DROP INDEX `+titleChildrenIndex+`;
CREATE INDEX catalog_titles_show ON catalog_titles(show_key, season, episode);
CREATE INDEX catalog_titles_show_seasons ON catalog_titles(show_key, season) WHERE type='season';
CREATE INDEX catalog_titles_episode_counts ON catalog_titles(show_key, season, release_known, released_ts, adult) WHERE type='episode' AND adult IS NOT NULL;
INSERT INTO catalog_titles(key,type,title,show_key,season,released_ts,child_count,fetched_at) VALUES
 (3000000000010001,'season','Season 1',2000000000000001,1,1577836800,2,1);
INSERT INTO catalog_titles(key,type,title,show_key,season,episode,released_ts,fetched_at) VALUES
 (4000000000010001,'episode','One',2000000000000001,1,1,1577836800,1),
 (4000000000010002,'episode','Two',2000000000000001,1,2,1578441600,1)`); err != nil {
		t.Fatal(err)
	}
	c.titleIndexesMissing.Store(&map[string]bool{})
	if err := c.LoadTitleIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if hint := c.indexedBy("catalog_titles_show_seasons"); hint != "" {
		t.Fatalf("a hint names an index that is not there: %q", hint)
	}
	count := func(when string) {
		t.Helper()
		res, err := c.queryAiredCounts(ctx, c.db, time.Now(), []core.RatingKey{show})
		if err != nil || res.shows[show].episodes != 2 || res.shows[show].seasons != 1 {
			t.Fatalf("%s: %+v, %v", when, res.shows[show], err)
		}
	}
	for _, index := range []string{"catalog_titles_show", "catalog_titles_show_seasons", "catalog_titles_episode_counts"} {
		if hint := c.oldIndexedBy(index); !strings.Contains(hint, index) {
			t.Errorf("no hint for %s, which is still there: %q", index, hint)
		}
	}
	count("with the old indexes")
	if _, err := c.db.ExecContext(ctx, `DROP INDEX catalog_titles_episode_counts`); err != nil {
		t.Fatal(err)
	}
	count("after one was dropped")
	if err := c.LoadTitleIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if hint := c.oldIndexedBy("catalog_titles_episode_counts"); hint != "" {
		t.Errorf("a hint names a dropped index: %q", hint)
	}
	count("with two of them")
	// One of that name that cannot answer the query.
	if _, err := c.db.ExecContext(ctx, `CREATE INDEX catalog_titles_episode_counts ON catalog_titles(show_key) WHERE type='movie'`); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadTitleIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := queryAiredCounts(ctx, c.db, c.db, time.Now(), []core.RatingKey{show}, c.oldIndexedBy); err == nil {
		t.Fatal("the index answers the query; the fixture no longer exercises the second try")
	}
	count("with one that does not fit")
	// The upgrade drops an index after a request has chosen its name, and the
	// catalogue has forgotten the old indexes by the time the query runs.
	named := 0
	res, err := c.queryAiredCountsBy(ctx, c.db, time.Now(), []core.RatingKey{show}, func(index string) string {
		hint := c.oldIndexedBy(index)
		if hint != "" {
			named++
		}
		if index == "catalog_titles_episode_counts" {
			if _, err := c.db.ExecContext(ctx, `DROP INDEX catalog_titles_show; DROP INDEX catalog_titles_show_seasons; DROP INDEX catalog_titles_episode_counts`); err != nil {
				t.Fatal(err)
			}
			c.titleIndexesMissing.Store(nil)
			c.titleIndexesOld.Store(nil)
		}
		return hint
	})
	if err != nil || named != 3 || res.shows[show].episodes != 2 {
		t.Fatalf("dropped after %d were named: %+v, %v", named, res.shows[show], err)
	}
}
