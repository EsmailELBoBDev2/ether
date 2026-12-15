package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/store"
)

func seedLiveTVSource(t *testing.T, db *sql.DB, src livetv.Source) {
	t.Helper()
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO livetv_sources(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, src.ID, string(raw)); err != nil {
		t.Fatal(err)
	}
}

func newIPTVLibraryTestApp(t *testing.T, catCfg config.Catalog) (*App, *librariesConsole) {
	t.Helper()
	ctx := context.Background()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, catCfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	libs, err := libraries.New(ctx, db, libraries.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cols, err := collections.New(db, cat, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	tv, err := livetv.New(livetv.Options{DB: db, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tv.Close() })
	a := &App{
		log:         slog.New(slog.DiscardHandler),
		cfg:         cfg,
		db:          db,
		catalog:     cat,
		collections: cols,
		libraries:   libs,
		livetv:      tv,
	}
	a.wireCatalogueSources()
	t.Cleanup(a.Close)
	return a, &librariesConsole{app: a}
}

func callLibraryAPI(t *testing.T, h http.Handler, method, path string, body any, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	return rec
}

func TestIPTVLibrarySourceDiscoveryAndValidation(t *testing.T) {
	a, c := newIPTVLibraryTestApp(t, config.Catalog{})
	h := c.handler()

	seedLiveTVSource(t, a.db, livetv.Source{
		ID:   "xtream-vod",
		Name: "North Star IPTV",
		VOD:  true,
		Auth: &livetv.SourceAuth{Type: "xtream", Server: "http://provider.invalid", Username: "u", Password: "p"},
	})
	seedLiveTVSource(t, a.db, livetv.Source{
		ID:   "xtream-live-only",
		Name: "Live Only Xtream",
		VOD:  false,
		Auth: &livetv.SourceAuth{Type: "xtream", Server: "http://provider.invalid", Username: "u", Password: "p"},
	})
	seedLiveTVSource(t, a.db, livetv.Source{
		ID:       "xtream-disabled",
		Name:     "Disabled Xtream",
		VOD:      true,
		Disabled: true,
		Auth:     &livetv.SourceAuth{Type: "xtream", Server: "http://provider.invalid", Username: "u", Password: "p"},
	})
	seedLiveTVSource(t, a.db, livetv.Source{
		ID:          "m3u-plain",
		Name:        "Plain M3U",
		VOD:         true,
		PlaylistURL: "http://provider.invalid/list.m3u",
	})

	var pickerResp struct {
		Sources []catalogueSource `json:"sources"`
	}
	rec := callLibraryAPI(t, h, http.MethodGet, "/catalogue-sources?picker=true", nil, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &pickerResp); err != nil {
		t.Fatal(err)
	}
	var iptvIDs []string
	for _, src := range pickerResp.Sources {
		if src.Group == "iptv" {
			iptvIDs = append(iptvIDs, src.ID)
			if src.ID == "iptv:xtream-vod" {
				if src.Name != "North Star IPTV" || src.IntegrationID != "xtream-vod" || !src.Enabled {
					t.Fatalf("unexpected iptv source metadata: %+v", src)
				}
				if !slices.Equal(src.MediaTypes, []string{"movie", "show"}) {
					t.Fatalf("mediaTypes = %v, want [movie show]", src.MediaTypes)
				}
			}
		}
	}
	if !slices.Equal(iptvIDs, []string{"iptv:xtream-vod"}) {
		t.Fatalf("picker IPTV sources = %v, want [iptv:xtream-vod]", iptvIDs)
	}

	var allResp struct {
		Sources []catalogueSource `json:"sources"`
	}
	rec = callLibraryAPI(t, h, http.MethodGet, "/catalogue-sources?includeDisabled=true", nil, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &allResp); err != nil {
		t.Fatal(err)
	}
	iptvIDs = nil
	for _, src := range allResp.Sources {
		if src.Group == "iptv" {
			iptvIDs = append(iptvIDs, src.ID)
		}
	}
	slices.Sort(iptvIDs)
	if !slices.Equal(iptvIDs, []string{"iptv:xtream-disabled", "iptv:xtream-vod"}) {
		t.Fatalf("includeDisabled IPTV sources = %v, want [iptv:xtream-disabled iptv:xtream-vod]", iptvIDs)
	}

	// Valid creations: movies and TV shows.
	callLibraryAPI(t, h, http.MethodPost, "/", map[string]any{
		"name":      "IPTV Movies",
		"mediaType": "movie",
		"sources":   []string{"iptv:xtream-vod"},
	}, http.StatusCreated)
	callLibraryAPI(t, h, http.MethodPost, "/", map[string]any{
		"name":      "IPTV Shows",
		"mediaType": "show",
		"sources":   []string{"iptv:xtream-vod"},
	}, http.StatusCreated)

	// Invalid creations: home-video, VOD-off, disabled, missing.
	for _, tc := range []map[string]any{
		{"name": "Bad Home Video", "mediaType": "home-video", "sources": []string{"iptv:xtream-vod"}},
		{"name": "Bad Live Only", "mediaType": "movie", "sources": []string{"iptv:xtream-live-only"}},
		{"name": "Bad Disabled", "mediaType": "movie", "sources": []string{"iptv:xtream-disabled"}},
		{"name": "Bad Missing", "mediaType": "movie", "sources": []string{"iptv:missing"}},
	} {
		callLibraryAPI(t, h, http.MethodPost, "/", tc, http.StatusBadRequest)
	}
}

func TestIPTVLibraryMatchingCountsBrowseAndLifecycle(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)

	a, c := newIPTVLibraryTestApp(t, config.Catalog{ReleaseMode: config.ModeDigital})
	h := c.handler()

	seedLiveTVSource(t, a.db, livetv.Source{
		ID:   "xtream-vod",
		Name: "North Star IPTV",
		VOD:  true,
		Auth: &livetv.SourceAuth{Type: "xtream", Server: srv.URL, Username: "u", Password: "p"},
	})

	// Seed catalog titles (including one non-browsable/digital-unreleased movie to verify bypass and one adult movie to verify exclusion).
	for _, title := range []core.Title{
		{Key: core.MovieKey(101), Type: core.TypeMovie, IDs: core.IDs{TMDB: 101}, Title: "Matched Movie 1", Year: 2020, Released: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Key: core.MovieKey(102), Type: core.TypeMovie, IDs: core.IDs{TMDB: 102}, Title: "Matched Movie 2", Year: 2025, Released: time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)},
		{Key: core.MovieKey(199), Type: core.TypeMovie, IDs: core.IDs{TMDB: 199}, Title: "Adult Movie", Adult: true, Year: 2020, Released: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Key: core.ShowKey(201), Type: core.TypeShow, IDs: core.IDs{TMDB: 201}, Title: "Matched Show 1", Year: 2021, Released: time.Date(2021, 5, 1, 0, 0, 0, 0, time.UTC)},
		{Key: core.ShowKey(202), Type: core.TypeShow, IDs: core.IDs{TMDB: 202}, Title: "Unlisted Show", Year: 2022, Released: time.Date(2022, 5, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if err := a.catalog.UpsertDetailedTitle(ctx, title); err != nil {
			t.Fatal(err)
		}
	}
	// Mark movie 102 non-browsable to verify IPTV library still exposes provider-matched VOD.
	if _, err := a.db.Exec(`UPDATE catalog_titles SET browsable=0 WHERE key=?`, int64(core.MovieKey(102))); err != nil {
		t.Fatal(err)
	}

	// Seed xtream_vod: duplicate quality variants for movie 101, matched movie 102, 3 unmatched movies (tmdb=0, unknown tmdb=9999, adult=199), 1 matched show, 1 unmatched show.
	vodRows := []struct {
		kind, id, title string
		tmdb            int64
	}{
		{"movie", "m1", "Matched Movie 1 [4K]", 101},
		{"movie", "m2", "Matched Movie 1 [1080p]", 101},
		{"movie", "m3", "Matched Movie 2", 102},
		{"movie", "m4", "No TMDB Film", 0},
		{"movie", "m5", "Unknown TMDB Film", 9999},
		{"movie", "m6", "Adult Film", 199},
		{"series", "s1", "Matched Show 1", 201},
		{"series", "s2", "Unmatched Series", 0},
	}
	for _, r := range vodRows {
		if _, err := a.db.Exec(
			`INSERT INTO xtream_vod(provider,kind,id,tmdb,title,year,revision,data) VALUES('xtream-vod',?,?,?,?,2020,'1','{}')`,
			r.kind, r.id, r.tmdb, r.title,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO xtream_vod_refresh(provider,refreshed,next,failures,error) VALUES('xtream-vod',?,0,0,'')`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	movieRec := callLibraryAPI(t, h, http.MethodPost, "/", map[string]any{
		"name":      "North Star Movies",
		"mediaType": "movie",
		"sources":   []string{"iptv:xtream-vod"},
	}, http.StatusCreated)
	var movieDTO libraryDTO
	if err := json.Unmarshal(movieRec.Body.Bytes(), &movieDTO); err != nil {
		t.Fatal(err)
	}

	showRec := callLibraryAPI(t, h, http.MethodPost, "/", map[string]any{
		"name":      "North Star Shows",
		"mediaType": "show",
		"sources":   []string{"iptv:xtream-vod"},
	}, http.StatusCreated)
	var showDTO libraryDTO
	if err := json.Unmarshal(showRec.Body.Bytes(), &showDTO); err != nil {
		t.Fatal(err)
	}

	// Verify per-kind matched & unmatched counts from /catalogue-sources.
	var reg struct {
		Sources []catalogueSource `json:"sources"`
	}
	rec := callLibraryAPI(t, h, http.MethodGet, "/catalogue-sources", nil, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	var iptvSrc *catalogueSource
	for i := range reg.Sources {
		if reg.Sources[i].ID == "iptv:xtream-vod" {
			iptvSrc = &reg.Sources[i]
			break
		}
	}
	if iptvSrc == nil {
		t.Fatal("iptv:xtream-vod missing from /catalogue-sources")
	}
	if iptvSrc.Health != "ok" || iptvSrc.ItemCount == nil || *iptvSrc.ItemCount != 3 || iptvSrc.Listed != 8 || iptvSrc.Unmatched != 4 {
		t.Fatalf("unexpected totals: %+v", iptvSrc)
	}
	wantMovie := catalogueKindCounts{Matched: 2, Unmatched: 3, Listed: 6}
	wantShow := catalogueKindCounts{Matched: 1, Unmatched: 1, Listed: 2}
	if iptvSrc.KindCounts["movie"] != wantMovie {
		t.Fatalf("movie kindCounts = %+v, want %+v", iptvSrc.KindCounts["movie"], wantMovie)
	}
	if iptvSrc.KindCounts["show"] != wantShow {
		t.Fatalf("show kindCounts = %+v, want %+v", iptvSrc.KindCounts["show"], wantShow)
	}

	// Verify protocol availability matches any standard catalogue library.
	for _, appInfo := range movieDTO.Presentations.Apps {
		if !appInfo.Available {
			t.Fatalf("protocol %s unavailable for IPTV movie library: %+v", appInfo.App, appInfo)
		}
	}

	// Browse movies library: returns exactly TMDB 101 & 102 (including non-browsable 102, excluding adult 199 and shows).
	movieLib, err := a.libraries.Get(ctx, movieDTO.ID)
	if err != nil {
		t.Fatal(err)
	}
	moviePage, err := a.catalog.Browse(ctx, core.BrowseQuery{Filter: libraryScopeFilter(movieLib, core.Filter{}), Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var movieTMDBs []int64
	for _, item := range moviePage.Items {
		movieTMDBs = append(movieTMDBs, item.IDs.TMDB)
	}
	slices.Sort(movieTMDBs)
	if !slices.Equal(movieTMDBs, []int64{101, 102}) {
		t.Fatalf("movie library titles = %v, want [101 102]", movieTMDBs)
	}

	// Browse shows library: returns exactly TMDB 201.
	showLib, err := a.libraries.Get(ctx, showDTO.ID)
	if err != nil {
		t.Fatal(err)
	}
	showPage, err := a.catalog.Browse(ctx, core.BrowseQuery{Filter: libraryScopeFilter(showLib, core.Filter{}), Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var showTMDBs []int64
	for _, item := range showPage.Items {
		showTMDBs = append(showTMDBs, item.IDs.TMDB)
	}
	if !slices.Equal(showTMDBs, []int64{201}) {
		t.Fatalf("show library titles = %v, want [201]", showTMDBs)
	}

	// Disabling VOD on the provider clears membership, surfaces inline status error for attached libraries, and rejects manual sync.
	seedLiveTVSource(t, a.db, livetv.Source{
		ID:   "xtream-vod",
		Name: "North Star IPTV",
		VOD:  false,
		Auth: &livetv.SourceAuth{Type: "xtream", Server: srv.URL, Username: "u", Password: "p"},
	})
	a.syncAllIPTVCatalogueSources(ctx)

	moviePage, err = a.catalog.Browse(ctx, core.BrowseQuery{Filter: libraryScopeFilter(movieLib, core.Filter{}), Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(moviePage.Items) != 0 {
		t.Fatalf("expected 0 items after turning VOD off, got %d", len(moviePage.Items))
	}

	rec = callLibraryAPI(t, h, http.MethodGet, "/catalogue-sources", nil, http.StatusOK)
	reg.Sources = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &reg); err != nil {
		t.Fatal(err)
	}
	iptvSrc = nil
	for i := range reg.Sources {
		if reg.Sources[i].ID == "iptv:xtream-vod" {
			iptvSrc = &reg.Sources[i]
			break
		}
	}
	if iptvSrc == nil || iptvSrc.Health != "error" || iptvSrc.LastError != "Turn on Use for movies & shows for this IPTV provider" {
		t.Fatalf("expected inline VOD-off error for attached source, got %+v", iptvSrc)
	}
	callLibraryAPI(t, h, http.MethodPost, "/catalogue-sources/iptv:xtream-vod/sync", nil, http.StatusBadRequest)

	// Re-enabling VOD allows manual sync to return 202 {"running": true}.
	seedLiveTVSource(t, a.db, livetv.Source{
		ID:   "xtream-vod",
		Name: "North Star IPTV",
		VOD:  true,
		Auth: &livetv.SourceAuth{Type: "xtream", Server: srv.URL, Username: "u", Password: "p"},
	})
	callLibraryAPI(t, h, http.MethodPost, "/catalogue-sources/iptv:xtream-vod/sync", nil, http.StatusAccepted)
}
