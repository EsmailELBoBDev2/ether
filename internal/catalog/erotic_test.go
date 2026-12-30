package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/state"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

type markedAPI struct{ *universeTMDB }

func (m markedAPI) MovieSummary(ctx context.Context, id int64) (*tmdb.MovieDetails, error) {
	d, err := m.universeTMDB.MovieSummary(ctx, id)
	if err == nil && id == 81 {
		err = json.Unmarshal([]byte(`{"softcore":true,"title":"LarchQuartz"}`), d)
	}
	return d, err
}

func checkMarkedShelf(t *testing.T, c *Catalog, want int) {
	t.Helper()
	ctx := core.WithSearchLocalOnly(t.Context())
	f := core.Filter{Type: core.TypeMovie}
	page, err := c.Browse(ctx, core.BrowseQuery{Filter: f, Limit: 10})
	if err != nil || len(page.Items) != want || page.Total != want {
		t.Errorf("browse: items %d total %d err %v, want %d", len(page.Items), page.Total, err, want)
	}
	if n, err := c.CountLibraryBrowse(ctx, f); err != nil || n != want {
		t.Errorf("count %d err %v want %d", n, err, want)
	}
	rows, err := c.Search(ctx, "LarchQuartz", []core.MediaType{core.TypeMovie}, 10)
	if err != nil || len(rows) != want {
		t.Errorf("search: %d err %v want %d", len(rows), err, want)
	}
	_, err = c.CachedGet(ctx, core.MovieKey(81))
	if want == 0 && !errors.Is(err, core.ErrNotFound) || want == 1 && err != nil {
		t.Errorf("cached get err %v want visibility %d", err, want)
	}
}
func TestEroticExportAndSwitch(t *testing.T) {
	ctx := t.Context()
	u := markedAPI{&universeTMDB{movies: []uMovie{{id: 81, date: "2001-01-01", pop: 11}}}}
	cfg := config.Catalog{MinPopularity: 5}
	c, err := New(store.OpenTest(t), u, cfg, nil, WithExports(u))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pass, err := c.runExportPass(ctx, false)
	if err != nil || len(pass.backlog) != 1 {
		t.Fatalf("export %v %v", pass, err)
	}
	if _, err = c.fillByID(ctx, false, pass.backlog, false, false); err != nil {
		t.Fatal(err)
	}
	c.SetTMDB(nil)
	for _, on := range []bool{false, true, false} {
		cfg.IncludeAdult = on
		c.UpdateConfig(cfg)
		want := 0
		if on {
			want = 1
		}
		checkMarkedShelf(t, c, want)
	}
}
func TestEroticCachedDetailAndExceptions(t *testing.T) {
	for _, tc := range []string{"cached", "local file", "plugin", "owner addition", "manual"} {
		t.Run(tc, func(t *testing.T) {
			c := newChunkTestCatalog(t)
			defer c.Close()
			ctx := t.Context()
			m := tmdb.Movie{ID: 81, Title: "LarchQuartz", ReleaseDate: "2001-01-01", Popularity: 51}
			row := c.movieToTitle(ctx, m)
			if tc == "manual" {
				row.ManualType = "movie"
			}
			if err := c.UpsertDetailedTitle(ctx, row); err != nil {
				t.Fatal(err)
			}
			checkMarkedShelf(t, c, 1)
			switch tc {
			case "manual":
				if _, err := c.db.ExecContext(ctx, "UPDATE catalog_titles SET manual_type='movie' WHERE key=?", row.Key); err != nil {
					t.Fatal(err)
				}
			case "local file":
				keepFile(t, c, row.Key)
			case "owner addition":
				if _, err := c.db.ExecContext(ctx, "INSERT INTO catalog_owner_includes(key,added_at) VALUES (?,1)", row.Key); err != nil {
					t.Fatal(err)
				}
				if err := c.reloadOwnerIncludes(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := json.Unmarshal([]byte(`{"softcore":true}`), &m); err != nil {
				t.Fatal(err)
			}
			title := c.movieDetailsToTitle(ctx, &tmdb.MovieDetails{Movie: m})
			if tc != "manual" {
				if err := c.UpsertDetailedTitle(ctx, title); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "cached" || tc == "plugin" {
				checkMarkedShelf(t, c, 0)
				if tc == "plugin" {
					row.Key = core.PluginKey(81)
					if !c.VisibleForViewer(&core.User{ID: 1, IsOwner: true}, &row) {
						t.Fatal("plugin library hidden")
					}
				}
			} else {
				checkMarkedShelf(t, c, 1)
			}
		})
	}
}
func TestEroticSeriesAndCredits(t *testing.T) {
	c := newChunkTestCatalog(t)
	defer c.Close()
	ctx := t.Context()
	show := core.ShowKey(82)
	keys := []core.RatingKey{show, core.SeasonKey(82, 1), core.EpisodeKey(82, 1, 1)}
	for j, k := range keys {
		row := core.Title{Key: k, Type: []core.MediaType{core.TypeShow, core.TypeSeason, core.TypeEpisode}[j], Title: "CedarQuartz", Released: time.Unix(1e9, 0)}
		if j > 0 {
			row.ShowKey = show
			row.Season = 1
			row.Episode = j - 1
		}
		if err := c.UpsertDetailedTitle(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	var r tmdb.MultiResult
	if err := json.Unmarshal([]byte(`{"media_type":"tv","name":"CedarQuartz","id":82,"popularity":25,"softcore":true,"first_air_date":"2001-01-01"}`), &r); err != nil {
		t.Fatal(err)
	}
	if !c.tvToTitle(ctx, r.AsTV()).Adult {
		t.Error("series mark lost")
	}
	written(t, c)
	for _, on := range []bool{false, true, false} {
		c.UpdateConfig(config.Catalog{IncludeAdult: on})
		for _, key := range keys {
			row, err := c.CachedTitle(ctx, key)
			if err != nil || row.Adult == on {
				t.Errorf("key %d on %t err %v", key, on, err)
			}
		}
		rows, _ := c.selectPersonWorks(ctx, &tmdb.PersonCombinedCredits{Cast: []tmdb.PersonCredit{{MultiResult: r}}})
		if (len(rows) > 0) != on {
			t.Errorf("credits %d on %t", len(rows), on)
		}
	}
}

func TestEroticOldCardAndReload(t *testing.T) {
	ctx := t.Context()
	db := store.OpenTest(t)
	key := core.MovieKey(81)
	row := core.Title{Key: key, Type: core.TypeMovie, Title: "LarchQuartz", Released: time.Unix(1e9, 0)}
	yes, no := true, false
	for i, on := range []bool{true, false, true, false} {
		c, err := New(db, nil, config.Catalog{IncludeAdult: on}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := c.UpsertDetailedTitle(ctx, row); err != nil {
				t.Fatal(err)
			}
			c.TMDBHidden(ctx, key, false, &yes)
		}
		if c.TMDBHidden(ctx, key, false, nil) == on || c.VisibleForViewer(nil, &row) != on || (len(c.FilterVisibility(ctx, []core.Title{row})) == 1) != on {
			t.Errorf("old card visible on %v", on)
		}
		if on {
			checkMarkedShelf(t, c, 1)
		} else {
			checkMarkedShelf(t, c, 0)
		}
		if i == 3 {
			if c.TMDBHidden(ctx, key, false, &no) {
				t.Fatal("explicit correction ignored")
			}
			c.UpdateConfig(config.Catalog{IncludeAdult: true})
			if !c.TMDBHidden(ctx, key, true, &yes) {
				t.Fatal("hard adult shown")
			}
			written(t, c)
			checkMarkedShelf(t, c, 0)
		}
		c.Close()
	}
}

func TestEroticOwnerAddsThenRemoves(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	defer c.Close()
	yes := true
	row := c.movieToTitle(ctx, tmdb.Movie{ID: 81, Title: "LarchQuartz", ReleaseDate: "2001-01-01", Popularity: 51, Softcore: &yes})
	if err := c.UpsertDetailedTitle(ctx, row); err != nil {
		t.Fatal(err)
	}
	if _, err := c.IncludeTitle(ctx, row.Key); err != nil {
		t.Fatal(err)
	}
	checkMarkedShelf(t, c, 1)
	if _, err := c.RemoveInclude(ctx, row.Key); err != nil {
		t.Fatal(err)
	}
	checkMarkedShelf(t, c, 0)
}

func TestEroticAgeLimitUnchanged(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	defer c.Close()
	yes := true
	row := c.movieToTitle(ctx, tmdb.Movie{ID: 81, Title: "LarchQuartz", ReleaseDate: "2001-01-01", Popularity: 51, Softcore: &yes})
	if err := c.UpsertDetailedTitle(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := c.storeRating(ctx, row.Key, false, "", "", "", nil, true); err != nil {
		t.Fatal(err)
	}
	c.UpdateConfig(config.Catalog{IncludeAdult: true})
	title, err := c.CachedGet(ctx, row.Key)
	if err != nil || title.EnforcementRating != "" {
		t.Fatalf("softcore became an age limit %v %v", title, err)
	}
}

func TestEroticSearchTail(t *testing.T) {
	c := newChunkTestCatalog(t)
	defer c.Close()
	tail, err := buildTailIndex(gzLines(t, `{"id":81,"original_title":"LarchQuartz","popularity":1}`), gzLines(t), (&namesBuilder{}).build(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.setTailIndex(tail)
	yes := true
	c.TMDBHidden(t.Context(), core.MovieKey(81), false, &yes)
	for _, on := range []bool{false, true, false} {
		c.UpdateConfig(config.Catalog{IncludeAdult: on})
		hits, _ := c.searchTail(parseSearchQuery("LarchQuartz"), true, false, 10)
		_, ok := c.tailEntry(core.MovieKey(81))
		if (len(hits) > 0) != on || ok != on {
			t.Errorf("tail hit when switch %v: %d %v", on, len(hits), ok)
		}
	}
}

func TestEroticExportThenDetailPreservesProgress(t *testing.T) {
	ctx := t.Context()
	u := &universeTMDB{movies: []uMovie{{id: 81, date: "2001-01-01", pop: 11}}}
	db := store.OpenTest(t)
	cfg := config.Catalog{MinPopularity: 5}
	c, err := New(db, u, cfg, nil, WithExports(u))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pass, err := c.runExportPass(ctx, false)
	if err != nil || len(pass.backlog) != 1 {
		t.Fatalf("export %v %v", pass, err)
	}
	if _, err = c.fillByID(ctx, false, pass.backlog, false, false); err != nil {
		t.Fatal(err)
	}
	k := core.MovieKey(81)
	if _, err := c.CachedGet(ctx, k); err != nil {
		t.Fatal(err)
	}
	s := state.New(db, state.Options{})
	if err := s.LegacyProgress(ctx, 1, k, 7*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Scrobble(ctx, 2, k); err != nil {
		t.Fatal(err)
	}
	d, err := (markedAPI{u}).MovieSummary(ctx, 81)
	if err != nil {
		t.Fatal(err)
	}
	detail := c.movieDetailsToTitle(ctx, d)
	if err := c.UpsertDetailedTitle(ctx, detail); err != nil {
		t.Fatal(err)
	}
	c.SetTMDB(nil)
	checkMarkedShelf(t, c, 0)
	if _, err := c.PostPlayTitle(ctx, k); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("post-play err %v", err)
	}
	cfg.IncludeAdult = true
	c.UpdateConfig(cfg)
	checkMarkedShelf(t, c, 1)
	if resume, err := s.Get(ctx, 1, k); err != nil || resume.ViewOffset != 7*time.Minute {
		t.Fatalf("resume %v %v", resume, err)
	}
	if watched, err := s.Get(ctx, 2, k); err != nil || watched.ViewCount != 1 {
		t.Fatalf("history %v %v", watched, err)
	}
}

// A file somebody keeps stays visible with the switch off, to every viewer, and
// the title is hidden again once the file is gone.
func TestEroticKeptFile(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	defer c.Close()
	key := core.MovieKey(81)
	if err := c.UpsertDetailedTitle(ctx, core.Title{Key: key, Type: core.TypeMovie, Title: "LarchQuartz", Released: time.Unix(1e9, 0), Popularity: 51}); err != nil {
		t.Fatal(err)
	}
	yes := true
	c.TMDBHidden(ctx, key, false, &yes)
	written(t, c)
	checkMarkedShelf(t, c, 0)
	keepFile(t, c, key)
	if err := c.RefreshLibraryMembership(ctx, core.LocalCatalogueSource(core.LibraryMovies)); err != nil {
		t.Fatal(err)
	}
	checkMarkedShelf(t, c, 1)
	family := core.User{ID: 2}
	if _, err := c.CachedGet(core.WithCatalogViewer(ctx, &family), key); err != nil {
		t.Fatalf("family viewer: %v", err)
	}
	if _, err := c.db.ExecContext(ctx, "DELETE FROM local_files"); err != nil {
		t.Fatal(err)
	}
	if err := c.RefreshLibraryMembership(ctx, core.LocalCatalogueSource(core.LibraryMovies)); err != nil {
		t.Fatal(err)
	}
	checkMarkedShelf(t, c, 0)
}

// written stores the marks that wait behind an answer, as the queue does.
func written(t *testing.T, c *Catalog) {
	t.Helper()
	if err := c.flushMarks(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// keepFile gives key a matched own file in the Movies library.
func keepFile(t *testing.T, c *Catalog, key core.RatingKey) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO libraries(id,key,name,source,media_type,created_at,updated_at) VALUES(1,'films','Films','local','movie',1,1)`,
		`INSERT INTO local_roots(id,library_id,path,created_at,updated_at) VALUES(1,1,'/films',1,1)`,
		`INSERT INTO local_files(id,root_id,relpath,match_state,title_key,created_at,updated_at) VALUES(1,1,'film','matched',` + strconv.FormatInt(int64(key), 10) + `,1,1)`,
	} {
		if _, err := c.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
}

// softcoreWalk answers as TMDB does: a softcore film only when it was asked for.
type softcoreWalk struct{ *universeTMDB }

func (w softcoreWalk) DiscoverMovies(ctx context.Context, p tmdb.DiscoverParams) (*tmdb.Paged[tmdb.Movie], error) {
	res, err := w.universeTMDB.DiscoverMovies(ctx, p)
	if err != nil {
		return nil, err
	}
	yes := true
	if !p.IncludeSoftcore {
		res.Results = nil
	}
	for i := range res.Results {
		res.Results[i].Softcore = &yes
	}
	return res, nil
}

// A title stored before the upgrade is hidden once the vote walk reads it
// again, with the switch off.
func TestEroticVoteWalkMarksStoredTitles(t *testing.T) {
	ctx := t.Context()
	u := softcoreWalk{&universeTMDB{movies: []uMovie{{id: 81, date: "2001-01-01", pop: 11, votes: 500}}}}
	c, err := New(store.OpenTest(t), u, config.Catalog{MinPopularity: 5, MinVotes: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.UpsertDetailedTitle(ctx, core.Title{Key: core.MovieKey(81), Type: core.TypeMovie, Title: "LarchQuartz", Released: time.Unix(1e9, 0), Popularity: 11}); err != nil {
		t.Fatal(err)
	}
	if err := c.walkDiscover(ctx, c.voteWalk(false), newSyncWriter(c)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CachedGet(ctx, core.MovieKey(81)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("still shown: %v", err)
	}
}

// A page of new marks is written with the rows it is about, and drops the
// cached lists once: the first walk marks titles by the thousand.
func TestEroticPageOfNewMarks(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	defer c.Close()
	// stored writes a page of 20 and answers how often the lists were dropped.
	stored := func(first int64, soft bool) uint64 {
		titles := make([]core.Title, 20)
		for i := range titles {
			titles[i] = c.movieToTitle(ctx, tmdb.Movie{ID: first + int64(i), Title: "LarchQuartz", ReleaseDate: "2001-01-01", Softcore: &soft})
		}
		before := c.writeGen.Load()
		if err := c.upsertSummaries(ctx, titles, false); err != nil {
			t.Fatal(err)
		}
		return uint64(c.writeGen.Load() - before)
	}
	added := stored(900, false)
	if got := stored(950, true); got != added {
		t.Errorf("new hidden titles dropped the lists %d times, plain ones %d", got, added)
	}
	refreshed := stored(900, false)
	if got := stored(900, true); got != refreshed+1 {
		t.Errorf("hiding stored titles dropped the lists %d times, a plain page %d", got, refreshed)
	}
	// Nothing is left for a second transaction.
	if len(c.unwritten) != 0 {
		t.Errorf("%d marks not written with their rows", len(c.unwritten))
	}
	var marks, hidden int
	if err := c.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM catalog_meta WHERE k LIKE 'tmdb-mark/%'),(SELECT COUNT(*) FROM catalog_titles WHERE adult=1)`).Scan(&marks, &hidden); err != nil || marks != 40 || hidden != 40 {
		t.Fatalf("marks %d hidden %d err %v", marks, hidden, err)
	}
}

func TestEroticMarkDoesNotWaitForWriter(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES('held','1')`); err != nil {
		t.Fatal(err)
	}
	answered := make(chan bool, 1)
	go func() {
		yes := true
		answered <- c.TMDBHidden(ctx, core.MovieKey(81), false, &yes)
	}()
	select {
	case hidden := <-answered:
		if !hidden {
			t.Error("shown with the switch off")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the answer waited for the writer")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := c.flushMarks(ctx); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT v FROM catalog_meta WHERE k=?`, "tmdb-mark/"+strconv.FormatInt(int64(core.MovieKey(81)), 10)).Scan(&raw); err != nil || raw != "softcore" {
		t.Fatalf("stored %q err %v", raw, err)
	}
}

// An own file can be matched before its title's row is stored: it is shown all
// the same.
func TestEroticNewOwnFile(t *testing.T) {
	ctx := t.Context()
	c := newChunkTestCatalog(t)
	defer c.Close()
	key := core.MovieKey(81)
	keepFile(t, c, key)
	yes := true
	title := c.movieToTitle(ctx, tmdb.Movie{ID: 81, Title: "LarchQuartz", ReleaseDate: "2001-01-01", Softcore: &yes, Popularity: 51})
	if err := c.upsertSummaries(ctx, []core.Title{title}, false); err != nil {
		t.Fatal(err)
	}
	checkMarkedShelf(t, c, 1)
}

// softcoreSearch finds one softcore film.
type softcoreSearch struct{ *universeTMDB }

func (softcoreSearch) SearchMovies(context.Context, string, int) (*tmdb.Paged[tmdb.Movie], error) {
	yes := true
	return &tmdb.Paged[tmdb.Movie]{Page: 1, TotalPages: 1, Results: []tmdb.Movie{{ID: 81, Title: "LarchQuartz", ReleaseDate: "2001-01-01", Softcore: &yes}}}, nil
}

// TMDB answers a viewer's search with softcore films: the switch decides.
func TestEroticViewerSearch(t *testing.T) {
	ctx := t.Context()
	for _, on := range []bool{false, true} {
		c, err := New(store.OpenTest(t), softcoreSearch{&universeTMDB{}}, config.Catalog{IncludeAdult: on}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		hits, err := c.fetchTitleSearch(ctx, "LarchQuartz", true, false, 10, 1)
		if err != nil || (len(hits) == 1) != on {
			t.Errorf("switch %t: %d hits err %v", on, len(hits), err)
		}
	}
}
