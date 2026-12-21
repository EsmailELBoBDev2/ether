package catalog_test

import (
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestRestrictedMovieLibraryCountUsesLiveLabelSet(t *testing.T) {
	ctx := t.Context()
	db := openCollectionLibraryCatalogDB(t)
	if store.DialectOf(db) != store.SQLite {
		t.Skip("SQLite library count")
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
	pg := int(contentrating.EnforceLevelOf("PG"))
	r := int(contentrating.EnforceLevelOf("R"))
	exec(`INSERT INTO catalog_titles(key,type,title,collection_name,show_key,manual_type,manual_library,
		content_rating_rank,browsable,released_ts)
		VALUES (1,'movie','Named','  FEATURED Clips  ',0,'',0,?,1,100),
		       (2,'movie','Unnamed','   ',0,'',0,?,1,100),
		       (3,'movie','Owner collection','Other',0,'',0,?,1,100),
		       (4,'movie','Unshared member','Other',0,'',0,?,1,100),
		       (5,'movie','Tag on show key','Other',50,'',0,?,1,100),
		       (6,'movie','Other manual library','Featured Clips',0,'movie',18,?,1,100),
		       (7,'movie','Over cap','Featured Clips',0,'',0,?,1,100),
		       (8,'movie','Unreleased','Featured Clips',0,'',0,?,1,?),
		       (9,'movie','Unknown release','Featured Clips',0,'',0,?,1,0),
		       (10,'movie','Private collection','Other',0,'',0,?,1,100)`,
		pg, pg, pg, pg, pg, pg, r, pg, now.Add(time.Minute).Unix(), pg, pg)
	exec(`INSERT INTO collections_specs(id,spec_json,owner_user_id) VALUES
		(71,'{"name":" Featured Clips "}',0),(72,'{"name":"Featured Clips"}',42)`)
	exec(`INSERT INTO collections_members(spec_id,pos,key,shared) VALUES (71,0,3,1),(71,1,4,0),(72,0,10,1)`)

	filter := core.Filter{Type: core.TypeMovie, ManualLibraryID: 17, MaxContentRating: "PG",
		IncludeCollectionNames: []string{"  FEATURED Clips  "}}
	check := func(want int) {
		t.Helper()
		request, stats := store.WithQueryStats(ctx)
		got, err := c.CountLibraryBrowse(request, filter)
		if err != nil || got != want {
			t.Fatalf("library count = %d, %v, want %d", got, err, want)
		}
		var counts int64
		for _, stmt := range stats.Statements() {
			if !strings.Contains(stmt.SQL, "SELECT COUNT(*) FROM catalog_titles t") {
				continue
			}
			counts += stmt.Count
			if !strings.HasPrefix(stmt.SQL, "WITH library_count_label_tags AS MATERIALIZED") ||
				strings.Contains(stmt.SQL, "catalog_owner_tags ot") {
				t.Fatalf("expected a statement-local tag set: %s", stmt.SQL)
			}
		}
		if counts != 1 {
			t.Fatalf("executed %d exact library counts, want 1", counts)
		}
	}
	check(3)
	exec(`INSERT INTO catalog_owner_tags(key,tag) VALUES(?,'featured clips')`, core.PluginKeyOffset+1)
	check(2) // A tag outside the movie library disables the unnamed fallback.
	exec(`INSERT INTO catalog_owner_tags(key,tag) VALUES (1,'featured clips'),(50,'featured clips')`)
	check(3) // The name and tag overlap on movie 1 and count it once.
	exec(`UPDATE collections_members SET shared=1 WHERE spec_id=71 AND key=4`)
	check(4)
	exec(`UPDATE catalog_titles SET manual_library=17 WHERE key=6`)
	check(5)
	c.SetNow(func() time.Time { return now.Add(2 * time.Minute) })
	check(6)
	exec(`DELETE FROM catalog_owner_tags WHERE tag='featured clips'`)
	check(6) // The unnamed movie returns and the tag-only movie drops out.
}
