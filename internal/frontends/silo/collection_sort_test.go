package silo

import (
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

func TestArrangeCollectionTitlesFiltersAndSorts(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2025, 1, d, 0, 0, 0, 0, time.UTC) }
	titles := []frontend.Title{
		{Title: "Old film", Type: frontend.TypeMovie, Released: day(1)},
		{Title: "New show", Type: frontend.TypeShow, Released: day(9)},
		{Title: "New film", Type: frontend.TypeMovie, Released: day(5)},
		{Title: "Old show", Type: frontend.TypeShow, Released: day(2)},
	}
	names := func(ts []frontend.Title) []string {
		var out []string
		for _, t := range ts {
			out = append(out, t.Title)
		}
		return out
	}
	got, err := arrangeCollectionTitles(slices.Clone(titles), "series", "-release_date", "")
	if err != nil || !slices.Equal(names(got), []string{"New show", "Old show"}) {
		t.Fatalf("series by newest = %v, %v", names(got), err)
	}
	got, err = arrangeCollectionTitles(slices.Clone(titles), "movie", "release_date", "asc")
	if err != nil || !slices.Equal(names(got), []string{"Old film", "New film"}) {
		t.Fatalf("movies by oldest = %v, %v", names(got), err)
	}
	got, err = arrangeCollectionTitles(slices.Clone(titles), "", "", "")
	if err != nil || !slices.Equal(names(got), names(titles)) {
		t.Fatalf("no sort keeps the collection order: %v, %v", names(got), err)
	}
	if _, err := arrangeCollectionTitles(slices.Clone(titles), "", "popularity", ""); err == nil {
		t.Fatal("an unknown sort must be refused")
	}
}
