package catalog_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	_ "github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

func TestCollectionLibraryWarmsHandPickedSummaryForRestrictedViewer(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	client := tmdb.New("testkey", nil, tmdb.WithBaseURL(fakeTMDB(t).URL))
	t.Cleanup(client.Close)
	c, err := catalog.New(db, client, config.Catalog{Region: "US"}, nil,
		catalog.WithLibraryPolicies(catalog.LibraryPolicies{MovieRules: []core.LibraryExclusion{{
			Name: "Excluded keyword", Match: "all", Scope: core.VisibilityEverywhere,
			Rules: []core.CollectionRule{{Field: "keyword", Op: "in", Value: json.RawMessage(`["dual identity"]`)}},
		}}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	libs, err := libraries.New(ctx, db, libraries.Options{})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := libs.CreateCollection(ctx, "Kids Movies", 71, core.TypeMovie, core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	c.SetTMDBDemand(func() catalog.TMDBDemand { return catalog.TMDBDemand{} })
	key := core.MovieKey(551)
	title := core.Title{Key: key, Type: core.TypeMovie, IDs: core.IDs{TMDB: 551}, Title: "Family Fun",
		Released: time.Date(2020, 5, 1, 0, 0, 0, 0, time.UTC)}
	if err := c.UpsertTitle(ctx, title, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO collections_members(spec_id,pos,key,shared) VALUES (71,0,?,1)`, key); err != nil {
		t.Fatal(err)
	}

	owner := &core.User{ID: 1, IsOwner: true}
	viewer := &core.User{ID: 2, AllowedLibraries: []core.LibraryID{lib.ID}, MaxContentRating: "PG"}
	check := func(u *core.User, want int) {
		t.Helper()
		viewCtx := core.WithCatalogViewer(ctx, u)
		page, err := c.Browse(viewCtx, core.BrowseQuery{Filter: core.Filter{
			Type: core.TypeMovie, CollectionMembers: lib.CollectionID, MaxContentRating: u.MaxContentRating,
		}, Limit: 10})
		if err != nil || len(page.Items) != want {
			t.Fatalf("viewer %d browse: %+v, %v, want %d titles", u.ID, page, err, want)
		}
		searchCtx := core.WithSearchLocalOnly(core.WithExplicitSearch(viewCtx))
		items, err := c.Search(searchCtx, "family fun", []core.MediaType{core.TypeMovie}, 10)
		if err != nil || len(items) != want {
			t.Fatalf("viewer %d search: %+v, %v, want %d titles", u.ID, items, err, want)
		}
	}
	check(owner, 1)
	check(viewer, 0)
	if warmed, err := c.WarmDetails(ctx, 1); err != nil || warmed != 1 {
		t.Fatalf("warm collection member: count %d, error %v", warmed, err)
	}
	check(viewer, 1)
}
