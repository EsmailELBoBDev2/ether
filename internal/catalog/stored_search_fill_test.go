package catalog

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// The online fill stores what live writes would have stored: the same names,
// postings, counts and spellings, whatever clients change while it runs and
// wherever it is stopped and started again.
func TestStoredSearchFillMatchesLiveWrites(t *testing.T) {
	stages := []string{"", "begin", "names", "compute", "append", "index", "exchange"}
	for _, stop := range stages {
		name := "uninterrupted"
		if stop != "" {
			name = "stopped after " + stop
		}
		t.Run(name, func(t *testing.T) {
			if store.DialectOf(newChunkTestCatalog(t).db) != store.SQLite {
				t.Skip("PostgreSQL fills in its own way")
			}
			ctx := t.Context()
			dir := t.TempDir()
			db, err := store.Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			c, err := New(db, nil, config.Catalog{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			released := c.now().Add(-72 * time.Hour)
			movie := func(id int, title string) core.Title {
				return core.Title{Key: core.MovieKey(int64(id)), Type: core.TypeMovie, Title: title, Released: released,
					Popularity: float64(id % 17), VoteCount: id * 3, CollectionID: int64(id % 9), CollectionName: fmt.Sprintf("Harbour %d Collection", id%9)}
			}
			var titles []core.Title
			for id := 1; id <= 600; id++ {
				titles = append(titles, movie(id, fmt.Sprintf("Quiet Harbour %d Señal", id)))
			}
			write := func(titles ...core.Title) {
				t.Helper()
				if err := c.upsertMany(ctx, titles, upsertOpts{detail: true, browsable: true}); err != nil {
					t.Fatal(err)
				}
			}
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(ctx, statement, args...); err != nil {
					t.Fatalf("%.60s: %v", statement, err)
				}
			}
			write(titles...)
			// The library as an upgrade finds it: nothing stored, all owed.
			exec(`DELETE FROM catalog_search_postings`)
			exec(`DELETE FROM catalog_search_spellings`)
			exec(`DELETE FROM catalog_search_lexemes`)
			exec(`UPDATE catalog_search_lexicon_progress SET last_key=0,pending=1`)

			// After each stage clients rename, add and remove titles.
			stopped := errors.New("stopped")
			round, arm := 0, stop
			c.fillStageDone = func(stage string) error {
				if stage == "finish" {
					return nil
				}
				round++
				write(movie(round, fmt.Sprintf("Renamed in %s %d", stage, round)), movie(1000+round, fmt.Sprintf("Added in %s %d", stage, round)))
				exec(`DELETE FROM catalog_titles WHERE key=?`, core.MovieKey(int64(100+round)))
				if stage == arm {
					arm = ""
					return stopped
				}
				return nil
			}
			err = c.fillStoredSearch(ctx, db)
			if stop != "" {
				if !errors.Is(err, stopped) {
					t.Fatalf("the fill did not stop: %v", err)
				}
				write(movie(50, "Renamed while stopped"))
				err = c.fillStoredSearch(ctx, db)
			}
			if err != nil {
				t.Fatal(err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*.side-*")); len(left) != 0 {
				t.Errorf("side files left: %v", left)
			}
			var tables, pending int
			if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM sqlite_schema WHERE name LIKE 'catalog\_search\_%\_fill' ESCAPE '\' OR name LIKE 'catalog\_search\_fill\_%' ESCAPE '\' OR name='catalog_search_postings_live'),
				(SELECT pending FROM catalog_search_lexicon_progress)`).Scan(&tables, &pending); err != nil || tables != 0 || pending != 0 {
				t.Fatalf("left behind: %d objects of the fill, pending %d, %v", tables, pending, err)
			}
			dump := func() map[string]string {
				t.Helper()
				out := map[string]string{"postings": postingRows(t, c, "catalog_search_postings")}
				for name, query := range map[string]string{
					"names":     `SELECT key||','||field||','||name||','||words AS r FROM catalog_search_lexemes ORDER BY key,field,name`,
					"frequency": `SELECT gram||','||documents||','||movies||','||shows||','||seasons||','||episodes||','||undated_movies||','||undated_shows AS r FROM catalog_search_frequency ORDER BY gram`,
					"spellings": `SELECT s.signature||','||s.word AS r FROM catalog_search_spellings s WHERE EXISTS(SELECT 1 FROM catalog_search_frequency f WHERE f.gram='v:'||s.word) ORDER BY s.signature,s.word`,
				} {
					var rows string
					if err := db.QueryRowContext(ctx, `SELECT COALESCE(group_concat(r,'|'),'') FROM (`+query+`)`).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					out[name] = rows
				}
				return out
			}
			got := dump()
			if len(got["postings"]) == 0 {
				t.Fatal("the fill stored nothing")
			}
			// Live writes of the same library, from nothing.
			exec(`DELETE FROM catalog_search_postings`)
			exec(`DELETE FROM catalog_search_spellings`)
			exec(`DELETE FROM catalog_search_lexemes`)
			exec(`INSERT INTO catalog_search_pending(kind,key) SELECT 'title',key FROM catalog_titles WHERE true ON CONFLICT(kind,key) DO UPDATE SET key=excluded.key`)
			exec(`INSERT INTO catalog_search_pending(kind,key) SELECT 'franchise',collection_id FROM catalog_franchises WHERE true ON CONFLICT(kind,key) DO UPDATE SET key=excluded.key`)
			want := dump()
			for name := range want {
				if got[name] != want[name] {
					t.Errorf("%s: the fill differs from live writes (%d and %d bytes)", name, len(got[name]), len(want[name]))
				}
			}
		})
	}
}
