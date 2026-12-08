package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debrid"
	"github.com/braedonsaunders/ether/internal/egress"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
	"github.com/braedonsaunders/ether/internal/resolver"
	"github.com/braedonsaunders/ether/internal/safefetch"
	"github.com/braedonsaunders/ether/internal/store"
)

type testArrDownloadSTRM struct {
	t *testing.T
}

func (f testArrDownloadSTRM) ResolveArrDownloadSTRM(_ context.Context, id string, link *url.URL) (core.Release, error) {
	f.t.Helper()
	if id != "radarr" || link.Host != "127.0.0.1:32400" || link.Query().Get("token") != "signed-link" {
		return core.Release{}, core.ErrSourceUnavailable
	}
	return core.Release{ID: "pinned", Protocol: core.ProtocolTorrent, Target: &core.ReleaseTarget{ExactFile: "movie.mkv"}}, nil
}

func TestArrOwnSTRMUsesExactGrabbedRelease(t *testing.T) {
	link, err := readArrSTRM(strings.NewReader("\ufeff#EXTM3U\n\nhttp://127.0.0.1:32400/arr-download/radarr/stream/id/0?token=signed-link\nhttp://other.local/ignored"))
	if err != nil {
		t.Fatal(err)
	}
	resolved, owned, err := resolveArrSTRM(context.Background(), testArrDownloadSTRM{t}, "radarr", link)
	if err != nil || !owned || resolved.ID != "pinned" || resolved.Target.ExactFile != "movie.mkv" {
		t.Fatalf("not the exact grabbed release: %+v %t %v", resolved, owned, err)
	}
	link.RawQuery = "token=invalid"
	if _, own, err := resolveArrSTRM(context.Background(), testArrDownloadSTRM{t}, "radarr", link); !own || err == nil {
		t.Fatal("an invalid Ether link was allowed to become an HTTP source")
	}
	if _, own, err := resolveArrSTRM(context.Background(), struct{}{}, "radarr", link); !own || err == nil {
		t.Fatal("an Ether link was allowed without the internal resolver")
	}
}

func TestArrSTRMHTTPRangeAndBlockedFallback(t *testing.T) {
	ctx := context.Background()
	var requests atomic.Int32
	mediaBytes := []byte(strings.Repeat("sample-video", 1024))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://[fd00:ec2::254]/metadata", http.StatusFound)
			return
		}
		if r.Header.Get("Range") == "" {
			t.Error("media opened without a Range request")
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "movie.mp4", time.Time{}, bytes.NewReader(mediaBytes))
	}))
	defer server.Close()
	policy := egress.Current()
	egress.Set(egress.Policy{Enabled: true})
	defer egress.Set(policy)
	guard := &safefetch.Guard{
		LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "media.test" {
				return []netip.Addr{netip.MustParseAddr("10.0.0.20")}, nil
			}
			return nil, fmt.Errorf("unknown host")
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if host != "10.0.0.20" {
				t.Errorf("blocked address reached the dialer: %s", host)
				return nil, errors.New("blocked")
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	service := debrid.NewService(config.Debrid{}, debrid.Options{DirectGuard: guard})
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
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
	root := t.TempDir()
	row := config.ArrIntegration{ID: "movies", Kind: "radarr", Name: "Movies", URL: "http://radarr.test", APIKey: "test-key",
		ArrSyncSettings: config.ArrSyncSettings{ArrPath: "/movies", EtherPath: root},
	}
	if err := cfg.Update(func(c *config.Config) error { c.ArrIntegrations = []config.ArrIntegration{row}; return nil }); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, db: db, catalog: cat, collections: cols, debrid: service}
	title := core.Title{Key: core.MovieKey(78), Type: core.TypeMovie, Title: "Movie", IDs: core.IDs{TMDB: 78}}
	item := collections.ArrItem{ID: 17, TMDB: 78, HasFile: true, MovieFile: collections.ArrFile{Path: "/movies/movie.strm"}}
	if err := a.refreshArrItem(ctx, row, item.ID, item, &title); err != nil {
		t.Fatal(err)
	}
	sources := adapters.NewStreamSources(arrFallbackIndexer{})
	sources.SetArrFiles(a.arrLocalReleases, a.prepareArrFile, a.openArrFile)
	engine := debrid.NewEngine(service, debrid.EngineOptions{Inner: sources.WrapEngine(nil)})
	defer engine.Close()
	req := core.SearchRequest{Type: core.TypeMovie, ArrTitleKey: title.Key, Title: title.Title, IDs: title.IDs}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "movie.strm"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("#EXTM3U\nhttp://media.test/movie.mp4\n")
	results, err := sources.Search(ctx, req)
	if err != nil || len(results) != 2 || requests.Load() != 0 {
		t.Fatalf("search should list a lazy STRM plus remote: %d, calls %d, %v", len(results), requests.Load(), err)
	}
	payload, err := sources.FetchNZB(ctx, results[0])
	if err != nil {
		t.Fatal(err)
	}
	media, err := engine.Open(ctx, results[0].ID, payload)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 32)
	if _, err := media.ReadAt(got, 64); err != nil || !bytes.Equal(got, mediaBytes[64:96]) {
		t.Errorf("bad media range: %q, %v", got, err)
	}
	_ = media.Close()
	if status := a.arrFileChecks.status(row); status == nil || status.Reachable != 1 {
		t.Fatalf("HTTP reachability: %+v", status)
	}
	for _, blocked := range []string{"http://169.254.169.254/latest/meta-data", "http://[fd00:ec2::254]/metadata", "http://127.0.0.1/media", "http://media.test/redirect"} {
		write(blocked)
		before := requests.Load()
		if _, err := sources.FetchNZB(ctx, results[0]); err == nil {
			t.Errorf("allowed %s", blocked)
		}
		want := int32(0)
		if strings.HasSuffix(blocked, "/redirect") {
			want++
		}
		if got := requests.Load() - before; got != want {
			t.Errorf("blocked link made %d requests, want %d", got, want)
		}
		if data, err := sources.FetchNZB(ctx, results[1]); err != nil || string(data) != "remote" {
			t.Fatalf("normal remote candidate did not remain available: %q, %v", data, err)
		}
	}
	if status := a.arrFileChecks.status(row); status == nil || status.Unreachable != 1 {
		t.Fatalf("STRM failure reachability: %+v", status)
	}
	write("http://media.test/movie.mp4\n" + strings.Repeat("#", maxArrSTRMBytes))
	if _, err := sources.FetchNZB(ctx, results[0]); err == nil {
		t.Fatal("cached STRM offer accepted a now-oversized file")
	}
	if found, err := sources.Search(ctx, req); err != nil || len(found) != 1 || found[0].ID != "remote" {
		t.Fatalf("oversized STRM did not fall back: %d, %v", len(found), err)
	}
}

func TestArrLocalReleasesAllowedDuringSpeculativePrewarm(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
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
	root := t.TempDir()
	row := config.ArrIntegration{
		ID:   "tv",
		Kind: "sonarr",
		Name: "Sonarr",
		URL:  "http://sonarr.test",
		ArrSyncSettings: config.ArrSyncSettings{
			ArrPath:   "/tv",
			EtherPath: root,
		},
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ArrIntegrations = []config.ArrIntegration{row}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, db: db, catalog: cat, collections: cols}

	show := core.Title{Key: core.ShowKey(81723), Type: core.TypeShow, Title: "Show", IDs: core.IDs{TMDB: 81723}}
	if err := os.WriteFile(filepath.Join(root, "ep1.mkv"), []byte("video-data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ep2.strm"), []byte("http://media.test/ep2.mkv"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "ep2.strm"), filepath.Join(root, "ep3-link.mkv")); err != nil {
		t.Fatal(err)
	}
	item := collections.ArrItem{
		ID:   1221,
		TMDB: 81723,
		EpisodePaths: []collections.ArrEpisodePath{
			{Season: 4, Episode: 6, Path: "/tv/ep1.mkv"},
			{Season: 4, Episode: 7, Path: "/tv/ep2.strm"},
			{Season: 4, Episode: 8, Path: "/tv/ep3-link.mkv"},
		},
	}
	if err := a.refreshArrItem(ctx, row, item.ID, item, &show); err != nil {
		t.Fatal(err)
	}
	rawItem, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE arr_titles SET data=? WHERE key=?`, string(rawItem), int64(show.Key)); err != nil {
		t.Fatal(err)
	}

	detailCtx := core.WithIndexerPurpose(ctx, core.IndexerPurposeDetail)
	unattendedCtx := core.WithUnattendedSearch(core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup))
	specCtx, cancelSpec := core.WithSpeculative(core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup))
	defer cancelSpec()
	bgCtx := core.WithBackgroundBudget(ctx, func(context.Context, string, string, int64) error { return nil })

	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "detail", ctx: detailCtx},
		{name: "unattended", ctx: unattendedCtx},
		{name: "speculative", ctx: specCtx},
		{name: "background", ctx: bgCtx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqMKV := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: show.Key, Season: 4, Episode: 6}
			releases := a.arrLocalReleases(tc.ctx, reqMKV)
			if len(releases) != 1 || releases[0].Name != "ep1.mkv" {
				t.Fatalf("arrLocalReleases(mkv) = %+v, want ep1.mkv", releases)
			}
			if _, err := a.prepareArrFile(tc.ctx, releases[0]); err != nil {
				t.Fatalf("prepareArrFile(mkv) failed under %s: %v", tc.name, err)
			}

			for _, ep := range []int{7, 8} {
				reqStrm := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: show.Key, Season: 4, Episode: ep}
				if got := a.arrLocalReleases(tc.ctx, reqStrm); len(got) != 0 {
					t.Fatalf("arrLocalReleases(ep%d strm) = %+v, want skipped under %s", ep, got, tc.name)
				}
				fg := a.arrLocalReleases(ctx, reqStrm)
				if len(fg) != 1 {
					t.Fatalf("foreground arrLocalReleases(ep%d strm) = %+v, want 1 release", ep, fg)
				}
				if _, err := a.prepareArrFile(tc.ctx, fg[0]); !errors.Is(err, core.ErrForegroundOnly) {
					t.Fatalf("prepareArrFile(ep%d strm) err = %v, want ErrForegroundOnly", ep, err)
				}
			}
		})
	}
}

func TestArrSTRMSymlinkChainsAndDirNotConfused(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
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
	root := t.TempDir()
	row := config.ArrIntegration{
		ID:   "tv",
		Kind: "sonarr",
		Name: "Sonarr",
		URL:  "http://sonarr.test",
		ArrSyncSettings: config.ArrSyncSettings{
			ArrPath:   "/tv",
			EtherPath: root,
		},
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.ArrIntegrations = []config.ArrIntegration{row}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfg, db: db, catalog: cat, collections: cols}

	// Regular target for multi-hop chain ending in .strm.
	if err := os.WriteFile(filepath.Join(root, "target.strm"), []byte("http://media.test/chain.mkv"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.strm", filepath.Join(root, "hop1.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hop1.mkv", filepath.Join(root, "chain-end.mkv")); err != nil {
		t.Fatal(err)
	}
	// Intermediate .strm symlink pointing to a non-.strm file (payload.txt).
	if err := os.WriteFile(filepath.Join(root, "payload.txt"), []byte("http://media.test/mid.mkv"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("payload.txt", filepath.Join(root, "mid.strm")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("mid.strm", filepath.Join(root, "chain-mid.mkv")); err != nil {
		t.Fatal(err)
	}
	// Broken symlink pointing to a missing .strm file.
	if err := os.Symlink(filepath.Join(root, "missing.strm"), filepath.Join(root, "broken-strm.mkv")); err != nil {
		t.Fatal(err)
	}
	// Directory named *.strm containing a regular .mkv file.
	if err := os.Mkdir(filepath.Join(root, "dir.strm"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dir.strm", "real.mkv"), []byte("video-data"), 0600); err != nil {
		t.Fatal(err)
	}

	show := core.Title{Key: core.ShowKey(81724), Type: core.TypeShow, Title: "Chains", IDs: core.IDs{TMDB: 81724}}
	item := collections.ArrItem{
		ID:   1222,
		TMDB: 81724,
		EpisodePaths: []collections.ArrEpisodePath{
			{Season: 1, Episode: 1, Path: "/tv/chain-end.mkv"},
			{Season: 1, Episode: 2, Path: "/tv/chain-mid.mkv"},
			{Season: 1, Episode: 3, Path: "/tv/broken-strm.mkv"},
			{Season: 1, Episode: 4, Path: "/tv/dir.strm/real.mkv"},
		},
	}
	if err := a.refreshArrItem(ctx, row, item.ID, item, &show); err != nil {
		t.Fatal(err)
	}
	rawItem, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE arr_titles SET data=? WHERE key=?`, string(rawItem), int64(show.Key)); err != nil {
		t.Fatal(err)
	}

	specCtx, cancelSpec := core.WithSpeculative(core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup))
	defer cancelSpec()

	// Broken symlink to .strm must be skipped under speculative work without recording unreachable.
	reqBroken := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: show.Key, Season: 1, Episode: 3}
	if got := a.arrLocalReleases(specCtx, reqBroken); len(got) != 0 {
		t.Fatalf("broken .strm symlink returned %+v under speculative", got)
	}
	if status := a.arrFileChecks.status(row); status != nil && status.Unreachable != 0 {
		t.Fatalf("speculative broken .strm symlink recorded unreachable: %+v", status)
	}

	// Both multi-hop .strm chains (ending in .strm and intermediate .strm) must be treated as .strm.
	for _, ep := range []int{1, 2} {
		req := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: show.Key, Season: 1, Episode: ep}
		if got := a.arrLocalReleases(specCtx, req); len(got) != 0 {
			t.Fatalf("ep%d .strm chain returned %+v under speculative", ep, got)
		}
		fg := a.arrLocalReleases(ctx, req)
		if len(fg) != 1 || fg[0].Size != 0 {
			t.Fatalf("foreground ep%d .strm chain = %+v, want 1 STRM release with size 0", ep, fg)
		}
		if _, err := a.prepareArrFile(specCtx, fg[0]); !errors.Is(err, core.ErrForegroundOnly) {
			t.Fatalf("speculative prepareArrFile(ep%d) = %v, want ErrForegroundOnly", ep, err)
		}
		// Foreground prepareArrFile must route through prepareArrSTRM (which fails with ErrSourceUnavailable
		// because debrid is nil), never returning a LocalPayload for raw disk playback.
		if payload, err := a.prepareArrFile(ctx, fg[0]); !errors.Is(err, core.ErrSourceUnavailable) || adapters.IsLocalPayload(payload) {
			t.Fatalf("foreground prepareArrFile(ep%d) = (%x, %v), want STRM path (ErrSourceUnavailable), not LocalPayload", ep, payload, err)
		}
		if f, err := a.openArrFile(ctx, fg[0].GUID); !errors.Is(err, core.ErrNotAvailable) {
			if f != nil {
				_ = f.Close()
			}
			t.Fatalf("openArrFile(ep%d) = %v, want ErrNotAvailable", ep, err)
		}
	}

	// Regular .mkv inside a directory named *.strm is NOT a .strm link.
	reqDir := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: show.Key, Season: 1, Episode: 4}
	gotDir := a.arrLocalReleases(specCtx, reqDir)
	if len(gotDir) != 1 || gotDir[0].Name != "real.mkv" {
		t.Fatalf("dir.strm/real.mkv = %+v, want real.mkv", gotDir)
	}
	payload, err := a.prepareArrFile(specCtx, gotDir[0])
	if err != nil || !adapters.IsLocalPayload(payload) {
		t.Fatalf("prepareArrFile(dir.strm/real.mkv) = (%x, %v), want LocalPayload", payload, err)
	}
}

func TestArrLocalReleasesSpeculativeBoundsHungMountAndCancelsWithCtx(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	movie := core.Title{Key: core.MovieKey(202), Type: core.TypeMovie, IDs: core.IDs{TMDB: 202}, Title: "Slow Mount", Released: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := cat.UpsertDetailedTitle(ctx, movie); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	radarr := config.ArrIntegration{ID: "radarr", Name: "Radarr", Kind: "radarr", URL: "http://radarr.test",
		ArrSyncSettings: config.ArrSyncSettings{ArrPath: "/arr/movies", EtherPath: root}}
	sonarr := config.ArrIntegration{ID: "sonarr", Name: "Sonarr", Kind: "sonarr", URL: "http://sonarr.test",
		ArrSyncSettings: config.ArrSyncSettings{ArrPath: "/arr/tv", EtherPath: root}}
	cfgStore, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Update(func(c *config.Config) error {
		c.ArrIntegrations = []config.ArrIntegration{radarr, sonarr}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfgStore, db: db, catalog: cat}

	itemJSON := `{"path":"/arr/movies/Slow Mount","hasFile":true,"movieFile":{"relativePath":"movie.mkv"}}`
	if _, err := db.ExecContext(ctx, `INSERT INTO arr_titles(source_id,arr_id,key,arr_url,data) VALUES(?,?,?,?,?)`,
		core.CatalogueSourceStorageKey(core.ArrCatalogueSourcePrefix+radarr.ID), 27, int64(movie.Key), radarr.URL, itemJSON); err != nil {
		t.Fatal(err)
	}

	movieReq := core.SearchRequest{Type: core.TypeMovie, ArrTitleKey: movie.Key, Title: movie.Title, IDs: movie.IDs}
	otherReq := core.SearchRequest{Type: core.TypeMovie, ArrTitleKey: core.MovieKey(999), Title: "Absent"}
	epReq := core.SearchRequest{Type: core.TypeEpisode, ArrTitleKey: movie.Key, Season: 1, Episode: 1}

	var openCalls atomic.Int32
	a.arrFileChecks.mu.Lock()
	a.arrFileChecks.opener = func(config.ArrIntegration, string, bool) (openedArrFile, error) {
		openCalls.Add(1)
		return openedArrFile{}, core.ErrNotAvailable
	}
	a.arrFileChecks.mu.Unlock()

	specCtx, cancelSpec := core.WithSpeculative(core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup))
	defer cancelSpec()
	if rels := a.arrLocalReleases(specCtx, otherReq); len(rels) != 0 {
		t.Fatalf("unexpected releases for absent title: %+v", rels)
	}
	if rels := a.arrLocalReleases(specCtx, epReq); len(rels) != 0 {
		t.Fatalf("unexpected releases for mismatched kind: %+v", rels)
	}
	if openCalls.Load() != 0 {
		t.Fatalf("filesystem opened %d times for absent/mismatched titles", openCalls.Load())
	}

	// Canceling the speculative ctx must abort immediately without waiting for
	// core.BackgroundFileProbeTimeout and without recording the file unreachable.
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		block := make(chan struct{})
		a.arrFileChecks.mu.Lock()
		a.arrFileChecks.sem = nil
		a.arrFileChecks.opener = func(config.ArrIntegration, string, bool) (openedArrFile, error) {
			openCalls.Add(1)
			close(entered)
			<-block
			return openedArrFile{}, core.ErrNotAvailable
		}
		a.arrFileChecks.mu.Unlock()

		cctx, cancel := context.WithCancel(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeWarmup))
		sctx, cancelS := core.WithSpeculative(cctx)
		defer cancelS()
		done := make(chan []core.Release, 1)
		go func() {
			done <- a.arrLocalReleases(sctx, movieReq)
		}()
		<-entered
		cancel()
		rels := <-done
		close(block)
		synctest.Wait()
		if len(rels) != 0 {
			t.Fatalf("canceled speculative probe returned %+v", rels)
		}
		if status := a.arrFileChecks.status(radarr); status != nil && status.Unreachable != 0 {
			t.Fatalf("caller cancellation falsely recorded unreachable: %+v", status)
		}
	})

	// A hung mount with an active speculative ctx must time out at core.BackgroundFileProbeTimeout
	// and leave status unknown.
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		a.arrFileChecks.mu.Lock()
		a.arrFileChecks.sem = nil
		a.arrFileChecks.opener = func(config.ArrIntegration, string, bool) (openedArrFile, error) {
			openCalls.Add(1)
			<-block
			return openedArrFile{}, core.ErrNotAvailable
		}
		a.arrFileChecks.mu.Unlock()
		sctx, cancelS := core.WithSpeculative(core.WithIndexerPurpose(t.Context(), core.IndexerPurposeWarmup))
		defer cancelS()
		start := time.Now()
		rels := a.arrLocalReleases(sctx, movieReq)
		elapsed := time.Since(start)
		if len(rels) != 0 {
			t.Fatalf("hung mount returned %+v", rels)
		}
		if elapsed != core.BackgroundFileProbeTimeout {
			t.Fatalf("hung mount took %v, want %v", elapsed, core.BackgroundFileProbeTimeout)
		}
		// prepareArrFile and openArrFile must also stay bounded by core.BackgroundFileProbeTimeout.
		guid := arrFileGUID(radarr, movie.Key, 0, 0, "/arr/movies/Slow Mount/movie.mkv")
		prepStart := time.Now()
		_, prepErr := a.prepareArrFile(sctx, core.Release{ID: "arr:test", GUID: guid})
		prepElapsed := time.Since(prepStart)
		if !errors.Is(prepErr, context.DeadlineExceeded) || prepElapsed != core.BackgroundFileProbeTimeout {
			t.Fatalf("prepareArrFile on hung mount = (%v, %v), want (DeadlineExceeded, %v)", prepErr, prepElapsed, core.BackgroundFileProbeTimeout)
		}
		openStart := time.Now()
		_, openErr := a.openArrFile(sctx, guid)
		openElapsed := time.Since(openStart)
		if !errors.Is(openErr, context.DeadlineExceeded) || openElapsed != core.BackgroundFileProbeTimeout {
			t.Fatalf("openArrFile on hung mount = (%v, %v), want (DeadlineExceeded, %v)", openErr, openElapsed, core.BackgroundFileProbeTimeout)
		}
		close(block)
		synctest.Wait()
	})
	a.arrFileChecks.mu.Lock()
	a.arrFileChecks.sem = nil
	a.arrFileChecks.mu.Unlock()
	if status := a.arrFileChecks.status(radarr); status != nil {
		t.Fatalf("timed-out file status = %+v, want unknown", status)
	}
}

func TestArrForegroundFileProbeWaitsForDisk(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "movie-*.mkv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	synctest.Test(t, func(t *testing.T) {
		row := config.ArrIntegration{ID: "movies"}
		app := &App{}
		app.arrFileChecks.opener = func(config.ArrIntegration, string, bool) (openedArrFile, error) {
			time.Sleep(12 * time.Second)
			return openedArrFile{file: file}, nil
		}
		ctx := core.WithIndexerPurpose(t.Context(), core.IndexerPurposePlayback)
		opened, err := app.checkArrFileContext(ctx, row, "movie.mkv", false, nil)
		if err != nil || opened.file != file {
			t.Fatalf("foreground open = %v, %v, want the file after disk wake-up", opened.file, err)
		}
		if status := app.arrFileChecks.status(row); status == nil || status.Reachable != 1 {
			t.Fatalf("foreground open status = %+v, want Reachable=1", status)
		}
	})
}

type emptyArrTestIndexer struct{}

func (emptyArrTestIndexer) Name() string { return "empty" }
func (emptyArrTestIndexer) Search(context.Context, core.SearchRequest) ([]core.Release, error) {
	return nil, nil
}
func (emptyArrTestIndexer) FetchNZB(context.Context, core.Release) ([]byte, error) {
	return nil, core.ErrNotAvailable
}

func writeSparseMediaFile(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("real-media-bytes")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestArrBackgroundAvailabilityCheckRejectsMissingLocalFile(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	cat, err := catalog.New(db, nil, config.Catalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cols, err := collections.New(db, cat, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	row := config.ArrIntegration{
		ID:   "movies",
		Kind: "radarr",
		Name: "Radarr",
		URL:  "http://radarr.test",
		ArrSyncSettings: config.ArrSyncSettings{
			ArrPath:   "/movies",
			EtherPath: root,
		},
	}
	if err := cfgStore.Update(func(c *config.Config) error {
		c.ArrIntegrations = []config.ArrIntegration{row}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: cfgStore, db: db, catalog: cat, collections: cols}

	sources := adapters.NewStreamSources(emptyArrTestIndexer{})
	sources.SetArrFiles(a.arrLocalReleases, a.prepareArrFile, a.openArrFile)
	engine := sources.WrapEngine(nil)
	resCfg := config.Defaults(t.TempDir())
	svc := resolver.New(sources, engine, db, resCfg, resolver.Options{})
	defer svc.Close()

	bgCtx := core.WithBackgroundBudget(ctx, func(context.Context, string, string, int64) error { return nil })
	const movieSize = 3 << 30 // 3 GiB sparse file satisfies default quality size floors

	// 0. Positive control: a present local Arr file IS marked available by background check.
	existing := core.Title{
		Key:      core.MovieKey(300),
		Type:     core.TypeMovie,
		Title:    "Present Movie",
		Year:     2024,
		IDs:      core.IDs{TMDB: 300},
		Released: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	existingName := "Present.Movie.2024.1080p.WEB-DL.H264.mkv"
	writeSparseMediaFile(t, filepath.Join(root, existingName), movieSize)
	existingItem := collections.ArrItem{ID: 30, TMDB: 300, HasFile: true, MovieFile: collections.ArrFile{Path: "/movies/" + existingName}}
	if err := a.refreshArrItem(ctx, row, existingItem.ID, existingItem, &existing); err != nil {
		t.Fatal(err)
	}
	if known, ready := svc.CheckChannelAvailability(bgCtx, &existing); !known || !ready {
		t.Fatalf("positive control: background check for existing local Arr file = (%t, %t), want (true, true)", known, ready)
	}

	// 1. Synced Arr entry whose file is already missing on disk must never be marked available.
	missing := core.Title{
		Key:      core.MovieKey(301),
		Type:     core.TypeMovie,
		Title:    "Gone Movie",
		Year:     2024,
		IDs:      core.IDs{TMDB: 301},
		Released: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	missingItem := collections.ArrItem{ID: 31, TMDB: 301, HasFile: true, MovieFile: collections.ArrFile{Path: "/movies/Gone.Movie.2024.1080p.WEB-DL.H264.mkv"}}
	if err := a.refreshArrItem(ctx, row, missingItem.ID, missingItem, &missing); err != nil {
		t.Fatal(err)
	}
	if _, ready := svc.CheckChannelAvailability(bgCtx, &missing); ready {
		t.Fatal("background check marked title available when local Arr file is missing")
	}
	if known, avail := svc.Available(ctx, missing.Key); known && avail {
		t.Fatal("availability table marked missing local Arr file available")
	}

	// 2. File present when searchCache is warmed (no availability verdict yet), then
	// deleted from disk: background check reuses the stale cached Arr release from
	// searchCache, validates it via prepareArrFile, and must reject it without marking available.
	staleSearch := core.Title{
		Key:      core.MovieKey(302),
		Type:     core.TypeMovie,
		Title:    "Stale Search Movie",
		Year:     2024,
		IDs:      core.IDs{TMDB: 302},
		Released: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	staleName := "Stale.Search.Movie.2024.1080p.WEB-DL.H264.mkv"
	stalePath := filepath.Join(root, staleName)
	writeSparseMediaFile(t, stalePath, movieSize)
	staleItem := collections.ArrItem{ID: 32, TMDB: 302, HasFile: true, MovieFile: collections.ArrFile{Path: "/movies/" + staleName}}
	if err := a.refreshArrItem(ctx, row, staleItem.ID, staleItem, &staleSearch); err != nil {
		t.Fatal(err)
	}
	specCtx, cancelSpec := core.WithSpeculative(core.WithIndexerPurpose(ctx, core.IndexerPurposeWarmup))
	defer cancelSpec()
	searched, err := svc.SearchReleases(specCtx, &staleSearch, resolver.SearchOptions{})
	if err != nil || len(searched.Releases) != 1 || searched.Releases[0].Rejected {
		t.Fatalf("SearchReleases warm = (%+v, %v), want 1 accepted local Arr release", searched, err)
	}
	if err := os.Remove(stalePath); err != nil {
		t.Fatal(err)
	}
	if _, ready := svc.CheckChannelAvailability(bgCtx, &staleSearch); ready {
		t.Fatal("background check marked title available from stale searchCache after local Arr file was deleted")
	}
	if known, avail := svc.Available(ctx, staleSearch.Key); known && avail {
		t.Fatal("availability table marked deleted local Arr file available from stale searchCache")
	}

	// 3. File present during speculative prewarm (warming verified health cache), then
	// deleted from disk and forgotten: both CheckChannelAvailability and VerifyFeedCandidate
	// must reject the missing local file even with a warm health cache.
	present := core.Title{
		Key:      core.MovieKey(303),
		Type:     core.TypeMovie,
		Title:    "Vanishing Movie",
		Year:     2024,
		IDs:      core.IDs{TMDB: 303},
		Released: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	fileName := "Vanishing.Movie.2024.1080p.WEB-DL.H264.mkv"
	filePath := filepath.Join(root, fileName)
	writeSparseMediaFile(t, filePath, movieSize)
	presentItem := collections.ArrItem{ID: 33, TMDB: 303, HasFile: true, MovieFile: collections.ArrFile{Path: "/movies/" + fileName}}
	if err := a.refreshArrItem(ctx, row, presentItem.ID, presentItem, &present); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Resolve(specCtx, core.ResolveRequest{Title: &present, Client: core.ClientCaps{Protocol: "vela", VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}}})
	if err != nil || res == nil {
		t.Fatalf("speculative prewarm failed for existing local Arr file: %+v, %v", res, err)
	}
	if err := os.Remove(filePath); err != nil {
		t.Fatal(err)
	}
	if err := svc.Forget(ctx, &present); err != nil {
		t.Fatal(err)
	}
	if _, ready := svc.CheckChannelAvailability(bgCtx, &present); ready {
		t.Fatal("background check marked title available after local Arr file was deleted")
	}
	if err := svc.VerifyFeedCandidate(bgCtx, &present, res.Release); !errors.Is(err, core.ErrSourceUnavailable) {
		t.Fatalf("VerifyFeedCandidate after file deletion = %v, want ErrSourceUnavailable", err)
	}
	if known, avail := svc.Available(ctx, present.Key); known && avail {
		t.Fatal("availability table marked deleted local Arr file available")
	}
}
