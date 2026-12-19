package catalog

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func matrixSearchCatalog(t *testing.T) (*Catalog, context.Context) {
	t.Helper()
	c := newChunkTestCatalog(t)
	ctx := context.Background()
	c.SetNow(func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) })
	titles := []core.Title{
		{Key: core.MovieKey(1), Type: core.TypeMovie, Title: "Matria", Year: 2023, Popularity: 4, VoteCount: 40},
		{Key: core.MovieKey(2), Type: core.TypeMovie, Title: "The Matrix", Year: 1999, Popularity: 85, VoteCount: 26000},
		{Key: core.MovieKey(3), Type: core.TypeMovie, Title: "The Matrix Reloaded", Year: 2003, Popularity: 60, VoteCount: 11000},
		{Key: core.MovieKey(4), Type: core.TypeMovie, Title: "The Matrix Revolutions", Year: 2003, Popularity: 55, VoteCount: 9500},
		{Key: core.MovieKey(5), Type: core.TypeMovie, Title: "The Matrix Resurrections", Year: 2021, Popularity: 50, VoteCount: 6000},
		{Key: core.ShowKey(6), Type: core.TypeShow, Title: "Matrix", Year: 1993, Popularity: 6, VoteCount: 30},
		{Key: core.MovieKey(7), Type: core.TypeMovie, Title: "The Animatrix", Year: 2003, Popularity: 20, VoteCount: 1500},
		{Key: core.MovieKey(8), Type: core.TypeMovie, Title: "Dot the i", Year: 2003, Popularity: 5, VoteCount: 200},
		{Key: core.MovieKey(9), Type: core.TypeMovie, Title: "Patrix", Year: 2015, Popularity: 3, VoteCount: 10},
	}
	for i := range titles {
		titles[i].Released = time.Date(titles[i].Year, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if err := c.upsertMany(ctx, titles, upsertOpts{browsable: true}); err != nil {
		t.Fatal(err)
	}
	waitSearchIndex(t, c, ctx)
	return c, ctx
}

// A search the typed words answer reads no spelling corrections: "matrix"
// finds the Matrix films, not Matria or Patrix one letter away, so a client
// that sorts the results by name does not list a near-miss above them.
func TestSearchCorrectsOnlyWhatTheTypedWordsMiss(t *testing.T) {
	c, ctx := matrixSearchCatalog(t)
	matrix := []string{"The Matrix", "Matrix", "The Matrix Reloaded", "The Matrix Revolutions", "The Matrix Resurrections"}
	for _, q := range []string{"Matrix", "matrix", "MATRIX", "the matrix"} {
		got := searchTitles(t, c, ctx, q)
		if len(got) < len(matrix) || got[0] != "The Matrix" {
			t.Errorf("Search(%q) = %v, want The Matrix first", q, got)
			continue
		}
		for _, title := range matrix {
			if !slices.Contains(got, title) {
				t.Errorf("Search(%q) = %v, missing %q", q, got, title)
			}
		}
		for _, near := range []string{"Matria", "Patrix"} {
			if slices.Contains(got, near) {
				t.Errorf("Search(%q) = %v, want no correction to %q", q, got, near)
			}
		}
		// Sequels keep the popularity order of their tier.
		if i, j := slices.Index(got, "The Matrix Reloaded"), slices.Index(got, "The Matrix Resurrections"); i > j {
			t.Errorf("Search(%q) = %v, want Reloaded above Resurrections", q, got)
		}
	}
	// A typo the typed words cannot answer is still corrected, and a typed
	// near-miss finds itself first.
	for q, want := range map[string]string{"matirx": "The Matrix", "the matirx": "The Matrix", "matria": "Matria", "patrix": "Patrix"} {
		if got := searchTitles(t, c, ctx, q); len(got) == 0 || got[0] != want {
			t.Errorf("Search(%q) = %v, want %q first", q, got, want)
		}
	}
}
