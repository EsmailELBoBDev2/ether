package catalog

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

func TestPersonIDUsesIndexedLocalIMDbCredits(t *testing.T) {
	db := store.OpenTest(t)
	rule := core.LibraryExclusion{
		Name: "French", MediaType: "movie", Match: "all", Scope: core.VisibilityEverywhere,
		Rules: []core.CollectionRule{{Field: "language", Op: "is", Value: json.RawMessage(`"fr"`)}},
	}
	cfg := config.Catalog{Exclusions: []core.LibraryExclusion{rule}}
	c, err := New(db, nil, cfg, nil, WithLibraryPolicies(testPolicies(cfg.Exclusions, cfg.VisibilityDefault)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx := core.WithExplicitSearch(t.Context())
	title := core.Title{
		Key: core.MovieKey(42), Type: core.TypeMovie, IDs: core.IDs{TMDB: 42},
		Title: "Known credit", Released: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		Cast: []core.Person{{TMDB: 6193, IMDB: "nm0000138", Name: "Actor", Role: "Lead"}},
	}
	if err := c.UpsertDetailedTitle(ctx, title); err != nil {
		t.Fatal(err)
	}
	hidden := title
	hidden.Key, hidden.IDs.TMDB, hidden.Language = core.MovieKey(43), 43, "fr"
	if err := c.UpsertDetailedTitle(ctx, hidden); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"nm0000138", "https://imdb.com/name/nm0000138", "tmdb:person:6193"} {
		hits, err := c.Search(ctx, query, []core.MediaType{core.TypeMovie}, 10)
		if err != nil || len(hits) != 1 || hits[0].Key != title.Key {
			t.Fatalf("%s: hits=%+v err=%v", query, hits, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO catalog_people(person_tmdb,imdb) VALUES(6194,'nm0000138')`); err != nil {
		t.Fatal(err)
	}
	if hits, err := c.Search(ctx, "nm0000138", []core.MediaType{core.TypeMovie}, 10); err != nil || len(hits) != 0 {
		t.Fatalf("ambiguous IMDb identity: hits=%+v err=%v", hits, err)
	}
}

func TestPersonIDSelectionKeepsBoundedPopularWorksPerType(t *testing.T) {
	c, err := New(store.OpenTest(t), nil, config.Catalog{MinPopularity: 1, MinVotes: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	credits := &tmdb.PersonCombinedCredits{ID: 6193}
	for i := 1; i <= 5*personSearchLimit; i++ {
		movie := tmdb.PersonCredit{MultiResult: tmdb.MultiResult{
			ID: int64(i), MediaType: "movie", Popularity: float64(i), ReleaseDate: "2020-01-01",
		}}
		credits.Cast = append(credits.Cast, movie, movie)
		show := tmdb.PersonCredit{Job: "Creator", MultiResult: tmdb.MultiResult{
			ID: int64(i), MediaType: "tv", Popularity: float64(i), FirstAirDate: "2020-01-01",
		}}
		credits.Crew = append(credits.Crew, show)
	}
	hits, selected := c.selectPersonWorks(t.Context(), credits)
	if len(hits) != 2*personSearchLimit || len(selected.Cast) != personSearchLimit || len(selected.Crew) != personSearchLimit {
		t.Fatalf("titles=%d cast=%d crew=%d", len(hits), len(selected.Cast), len(selected.Crew))
	}
	for _, group := range [][]tmdb.PersonCredit{selected.Cast, selected.Crew} {
		for i, credit := range group {
			if want := int64(5*personSearchLimit - i); credit.ID != want {
				t.Fatalf("%s rank %d: id=%d want %d", credit.MediaType, i, credit.ID, want)
			}
		}
	}
}
