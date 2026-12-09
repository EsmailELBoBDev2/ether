package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/localmedia"
	"github.com/braedonsaunders/ether/internal/localmedia/identify"
	"github.com/braedonsaunders/ether/internal/store"
)

func fakeStat(files map[string]int64) arrStatSize {
	return func(p string) (int64, bool) {
		size, ok := files[filepath.Clean(p)]
		return size, ok
	}
}

func TestDiscoverArrMappings(t *testing.T) {
	row := config.ArrIntegration{ID: "r1", Kind: "radarr", Name: "Radarr", URL: "http://radarr.test", APIKey: "k"}
	known := []collections.ArrKnownFile{
		{Path: "/movies/A/a.mkv", Size: 100},
		{Path: "/movies/B/b.mkv", Size: 200},
		{Path: "/other/C/c.mkv", Size: 50},
	}
	ether := string(filepath.Separator) + filepath.Join("mnt", "media", "movies")
	files := map[string]int64{
		filepath.Join(ether, "A", "a.mkv"): 100,
		filepath.Join(ether, "B", "b.mkv"): 200,
	}
	disc := DiscoverArrMappings(row, []string{"/movies", "/other"}, known, []string{ether}, fakeStat(files))
	if len(disc.Mappings) != 1 || disc.Mappings[0].EtherRoot != ether || disc.Mappings[0].Manual {
		t.Fatalf("mappings: %+v", disc.Mappings)
	}
	if len(disc.Unseen) != 1 || disc.Unseen[0] != "/other" {
		t.Fatalf("unseen: %+v", disc.Unseen)
	}

	// A present file with the wrong size rejects the candidate.
	files[filepath.Join(ether, "B", "b.mkv")] = 999
	disc = DiscoverArrMappings(row, []string{"/movies"}, known, []string{ether}, fakeStat(files))
	if len(disc.Mappings) != 0 || len(disc.Unseen) != 1 {
		t.Fatalf("wrong-size mapping accepted: %+v", disc)
	}

	// The owner's manual mapping always wins, even with no evidence.
	row.ArrPath, row.EtherPath = "/movies", "/owner/movies"
	disc = DiscoverArrMappings(row, []string{"/movies"}, nil, nil, fakeStat(nil))
	if len(disc.Mappings) != 1 || !disc.Mappings[0].Manual || disc.Mappings[0].EtherRoot != "/owner/movies" {
		t.Fatalf("manual mapping lost: %+v", disc.Mappings)
	}
}

func arrRootsTestApp(t *testing.T) *App {
	t.Helper()
	ctx := context.Background()
	db := store.OpenTest(t)
	libs, err := libraries.New(ctx, db, libraries.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &App{cfg: cfg, db: db, libraries: libs, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func seedArrSnapshot(t *testing.T, a *App, row config.ArrIntegration, item collections.ArrItem, key core.RatingKey) {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	source := core.CatalogueSourceStorageKey(core.ArrCatalogueSourcePrefix + row.ID)
	if _, err := a.db.ExecContext(context.Background(),
		`INSERT INTO arr_titles(source_id,arr_id,key,arr_url,data) VALUES(?,?,?,?,?)`,
		source, item.ID, int64(key), row.URL, string(data)); err != nil {
		t.Fatal(err)
	}
}

func writeBackdated(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiscoverArrLocalRootsFakeArr(t *testing.T) {
	ctx := context.Background()
	a := arrRootsTestApp(t)
	etherRoot := t.TempDir()
	body := strings.Repeat("v", 4096)
	writeBackdated(t, etherRoot, "Film (2001)/film.mkv", body)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/rootfolder" {
			_, _ = fmt.Fprint(w, `[{"id":1,"path":"/movies"},{"id":2,"path":"/missing"}]`)
			return
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	row := config.ArrIntegration{ID: "radarr-1", Kind: "radarr", Name: "Radarr", URL: server.URL, APIKey: "k"}
	if err := row.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := a.cfg.Update(func(c *config.Config) error { c.ArrIntegrations = []config.ArrIntegration{row}; return nil }); err != nil {
		t.Fatal(err)
	}
	seedArrSnapshot(t, a, row, collections.ArrItem{
		ID: 5, TMDB: 603, HasFile: true, Path: "/movies/Film (2001)",
		MovieFile: collections.ArrFile{RelativePath: "film.mkv", Size: int64(len(body))},
	}, core.MovieKey(603))

	// Discovery checks candidates against real files; seed the same
	// folder as an existing local root so it is among the candidates.
	svc := a.localMediaService()
	disc, err := a.discoverArrLocalRoots(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Mappings) != 0 {
		t.Fatalf("mapping invented without a candidate folder: %+v", disc.Mappings)
	}
	// Point a manual mapping at the real folder: roots appear.
	row.ArrPath, row.EtherPath = "/movies", etherRoot
	if err := a.cfg.Update(func(c *config.Config) error { c.ArrIntegrations = []config.ArrIntegration{row}; return nil }); err != nil {
		t.Fatal(err)
	}
	disc, err = a.discoverArrLocalRoots(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Mappings) != 1 || disc.Mappings[0].EtherRoot != filepath.Clean(etherRoot) {
		t.Fatalf("mappings: %+v", disc.Mappings)
	}
	roots, err := svc.ListRoots(ctx, 0)
	if err != nil || len(roots) != 1 || roots[0].Path != filepath.Clean(etherRoot) {
		t.Fatalf("roots: %+v %v", roots, err)
	}
	libs, err := a.libraries.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, lib := range libs {
		if lib.Name == "Movies on disk" && lib.Source == core.LibraryLocalFolders {
			found = true
		}
	}
	if !found {
		t.Fatalf("Movies on disk library missing: %+v", libs)
	}
	if msg := a.arrFolderError(ctx, row); msg != "Ether can't see Radarr's folder /missing" {
		t.Fatalf("folder error: %q", msg)
	}
	// Arr identity reaches the scanner through the mapping.
	infos, err := a.localArrForRoot(ctx, localmedia.Root{Path: etherRoot})
	if err != nil || infos["Film (2001)/film.mkv"].IDs.TMDB != 603 {
		t.Fatalf("arr identity: %+v %v", infos, err)
	}
}

func TestArrWebhookTargetedDirs(t *testing.T) {
	ctx := context.Background()
	a := arrRootsTestApp(t)
	root := t.TempDir()
	writeBackdated(t, root, "Show/Season 01/ep.mkv", "x")
	svc := a.localMediaService()
	lib, err := a.libraries.CreateLocalFolders(ctx, "Shows on disk", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	localRoot, err := svc.CreateRoot(ctx, lib.ID, root)
	if err != nil {
		t.Fatal(err)
	}
	row := config.ArrIntegration{ID: "sonarr-1", Kind: "sonarr", Name: "Sonarr", URL: "http://sonarr.test", APIKey: "k",
		ArrSyncSettings: config.ArrSyncSettings{ArrPath: "/tv", EtherPath: root}}
	var event arrEvent
	payload := `{"eventType":"Download","series":{"id":9,"path":"/tv/Show"},"episodeFile":{"relativePath":"Season 01/ep.mkv"}}`
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		t.Fatal(err)
	}
	dirs := a.arrEventDirs(ctx, row, event.filePaths())
	want := [2]string{strconv.FormatInt(localRoot.ID, 10), "Show/Season 01"}
	if len(dirs) != 1 || dirs[0] != want {
		t.Fatalf("dirs: %+v want %v", dirs, want)
	}
	// A delete of a now-missing file rescans its parent folder only.
	if err := os.Remove(filepath.Join(root, "Show", "Season 01", "ep.mkv")); err != nil {
		t.Fatal(err)
	}
	dirs = a.arrEventDirs(ctx, row, []string{"/tv/Show/Season 01/ep.mkv"})
	if len(dirs) != 1 || dirs[0] != want {
		t.Fatalf("delete dirs: %+v want %v", dirs, want)
	}
}

type arrTestSearcher struct{}

func (arrTestSearcher) Search(_ context.Context, query string, _ int, kind string) ([]identify.Candidate, error) {
	if strings.Contains(strings.ToLower(query), "matrix") && kind == "movie" {
		return []identify.Candidate{{IDs: identify.IDs{TMDB: 603}, Title: "The Matrix", Year: 1999, Kind: "movie"}}, nil
	}
	return nil, nil
}

func scanAndPlay(t *testing.T, a *App, root string) {
	t.Helper()
	ctx := context.Background()
	svc := a.localMediaService()
	lib, err := a.libraries.CreateLocalFolders(ctx, "Local folders", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	localRoot, err := svc.CreateRoot(ctx, lib.ID, root)
	if err != nil {
		t.Fatal(err)
	}
	runner := localmedia.NewRunner(svc, localmedia.RunnerOptions{
		Searcher:   arrTestSearcher{},
		ArrForRoot: a.localArrForRoot,
		SettleAge:  time.Millisecond,
	})
	id := strconv.FormatInt(localRoot.ID, 10)
	if _, err := runner.ScanRoot(ctx, id); err != nil {
		t.Fatal(err)
	}
	rels, err := svc.LocalReleases(ctx, localmedia.IdentityFromIDs(core.IDs{TMDB: 603}, "movie"), -1, 0)
	if err != nil || len(rels) != 1 {
		t.Fatalf("releases: %+v %v", rels, err)
	}
	f, err := svc.OpenGUID(ctx, rels[0].GUID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 4)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "vvvv" {
		t.Fatalf("play read: %q %v", buf, err)
	}
}

func TestLocalFlowWithoutArr(t *testing.T) {
	a := arrRootsTestApp(t)
	root := t.TempDir()
	writeBackdated(t, root, "The Matrix (1999)/The Matrix (1999).mkv", strings.Repeat("v", 4096))
	scanAndPlay(t, a, root)
}

func TestLocalFlowWithUnreachableArr(t *testing.T) {
	a := arrRootsTestApp(t)
	row := config.ArrIntegration{ID: "radarr-x", Kind: "radarr", Name: "Radarr", URL: "http://127.0.0.1:1", APIKey: "k"}
	if err := row.Normalize(); err != nil {
		t.Fatal(err)
	}
	if err := a.cfg.Update(func(c *config.Config) error { c.ArrIntegrations = []config.ArrIntegration{row}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.discoverArrLocalRoots(context.Background(), row); err == nil {
		t.Fatal("discovery against an unreachable Arr should fail")
	}
	root := t.TempDir()
	writeBackdated(t, root, "The Matrix (1999)/The Matrix (1999).mkv", strings.Repeat("v", 4096))
	scanAndPlay(t, a, root)
}

func TestMigrateArrFileReleases(t *testing.T) {
	ctx := context.Background()
	a := arrRootsTestApp(t)
	root := t.TempDir()
	writeBackdated(t, root, "The Matrix (1999)/The Matrix (1999).mkv", strings.Repeat("v", 4096))
	scanAndPlay(t, a, root)

	old := core.Release{ID: "arr:old", GUID: "arr-file:radarr-1:603:0:0:deadbeef", Name: "The Matrix (1999).mkv", Protocol: "direct", Size: 4096}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	key := core.MovieKey(603)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO resolver_pins(rating_key, release_id, release_json, pinned_at) VALUES(?,?,?,1)`,
		int64(key), old.ID, string(data)); err != nil {
		t.Fatal(err)
	}
	moved, err := a.migrateArrFileReleases(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("moved %d, %v", moved, err)
	}
	var id, stored string
	if err := a.db.QueryRowContext(ctx, `SELECT release_id, release_json FROM resolver_pins WHERE rating_key=?`, int64(key)).Scan(&id, &stored); err != nil {
		t.Fatal(err)
	}
	var got core.Release
	if err := json.Unmarshal([]byte(stored), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.GUID, "local-file:") || got.ID != id || got.ID == old.ID {
		t.Fatalf("pin not migrated: %+v", got)
	}
	// A second pass moves nothing.
	if moved, err := a.migrateArrFileReleases(ctx); err != nil || moved != 0 {
		t.Fatalf("second pass moved %d, %v", moved, err)
	}
}

func TestImportLocalFoldersPlugin(t *testing.T) {
	ctx := context.Background()
	a := arrRootsTestApp(t)
	root := t.TempDir()
	writeBackdated(t, root, "Film/film.mkv", strings.Repeat("v", 2048))
	pluginID := "tv.ether.examples.local-folders"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO plugins_installed(id,name,version,manifest,enabled,installed_at,updated_at) VALUES(?,?,?,?,1,1,1)`,
		pluginID, "Local folders", "1.4.3", "{}"); err != nil {
		t.Fatal(err)
	}
	grants, _ := json.Marshal(map[string]any{"folders": []string{root}})
	if _, err := a.db.ExecContext(ctx, `INSERT INTO plugins_grants(plugin,grants) VALUES(?,?)`, pluginID, string(grants)); err != nil {
		t.Fatal(err)
	}
	matchKey := `match:` + mustJSON(t, []string{root, "Film"})
	if _, err := a.db.ExecContext(ctx, `INSERT INTO plugins_kv(plugin,kkey,value,size) VALUES(?,?,?,?)`,
		pluginID, matchKey, []byte(`{"tmdbId":603,"type":"movie"}`), 26); err != nil {
		t.Fatal(err)
	}
	a.importLocalFoldersPlugin(ctx)
	svc := a.localMediaService()
	roots, err := svc.ListRoots(ctx, 0)
	if err != nil || len(roots) != 1 {
		t.Fatalf("roots: %+v %v", roots, err)
	}
	matches, err := svc.ImportedMatches(ctx, roots[0].ID)
	if err != nil || len(matches) != 1 || matches[0].TMDB != 603 || matches[0].Dir != "Film" || matches[0].Kind != "movie" {
		t.Fatalf("matches: %+v %v", matches, err)
	}
	var enabled int
	if err := a.db.QueryRowContext(ctx, `SELECT enabled FROM plugins_installed WHERE id=?`, pluginID).Scan(&enabled); err != nil || enabled != 0 {
		t.Fatalf("plugin still enabled: %d %v", enabled, err)
	}
	// The override applies as a manual match after a scan.
	runner := localmedia.NewRunner(svc, localmedia.RunnerOptions{SettleAge: time.Millisecond})
	if _, err := runner.ScanRoot(ctx, strconv.FormatInt(roots[0].ID, 10)); err != nil {
		t.Fatal(err)
	}
	rels, err := svc.LocalReleases(ctx, localmedia.IdentityFromIDs(core.IDs{TMDB: 603}, "movie"), -1, 0)
	if err != nil || len(rels) != 1 {
		t.Fatalf("imported match did not play: %+v %v", rels, err)
	}
	// Once only: a second run changes nothing.
	a.importLocalFoldersPlugin(ctx)
	if roots, _ := svc.ListRoots(ctx, 0); len(roots) != 1 {
		t.Fatalf("second import duplicated roots: %+v", roots)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
