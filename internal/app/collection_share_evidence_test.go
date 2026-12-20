package app

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/safety"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestCollectionShareEvidenceIncludesNonBrowsableMembers(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cat.Close)
	policy, err := safety.New(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	policy.SetOwnerTags(cat)
	policy.SetPlexShare(func(*core.User) safety.PlexShare {
		return safety.PlexShare{FilterMovies: "label=Kids", FilterTelevision: "label!=Kids"}
	})
	viewer := &core.User{ID: 2}
	for _, title := range []core.Title{
		{Key: core.MovieKey(1), IDs: core.IDs{TMDB: 1}, Type: core.TypeMovie, Title: "Allowed"},
		{Key: core.MovieKey(2), IDs: core.IDs{TMDB: 2}, Type: core.TypeMovie, Title: "Excluded", CollectionName: "Other"},
	} {
		if err := cat.UpsertDetailedTitle(ctx, title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, "UPDATE catalog_titles SET browsable=0 WHERE key=?", core.MovieKey(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO catalog_owner_tags(key,tag) VALUES(?,'kids')", core.MovieKey(1)); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for id := int64(1); id <= 20; id++ {
		plain := 1
		if id == 2 {
			plain = -1 // A legacy build has no published membership fact.
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO collections_specs(id,spec_json,members_plain) VALUES(?,'{}',?)", id, plain); err != nil {
			t.Fatal(err)
		}
		key := core.MovieKey(2)
		if id == 1 {
			key = core.MovieKey(1)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO collections_members(spec_id,pos,key,shared) VALUES(?,0,?,1)", id, key); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, size := range []int{2, len(ids)} {
		measured, stats := store.WithQueryStats(ctx)
		excluded, err := policy.CollectionsExcludedByShareLabels(measured, viewer, core.TypeMovie, ids[:size])
		if err != nil || len(excluded) != size-2 || excluded[1] || excluded[2] {
			t.Fatalf("%d specs: exclusions %v, err %v", size, excluded, err)
		}
		if got := stats.Queries(); got > 1 {
			t.Fatalf("%d specs: share evidence used %d statements", size, got)
		}
	}
}
