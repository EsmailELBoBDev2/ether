package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/agent/tools"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/perfharness"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/studio"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestRouteScalingSweep(t *testing.T) {
	mode := os.Getenv(PerfGateEnv)
	if *perfGateFlag != "" {
		mode = *perfGateFlag
	}
	if mode == "" || mode == "matrix" {
		t.Skip("use -perf-gate=quick, -perf-gate=large, or -perf-gate=xlarge")
	}
	small, large := perfharness.SmallScale, perfharness.LargeScale
	switch {
	case mode == "xlarge":
		small, large = perfharness.XLargeScale.Divide(10), perfharness.XLargeScale
	case mode == "quick" || testing.Short():
		small, large = small.Divide(10), small
	}
	var partial *os.File
	path := os.Getenv("ETHER_ROUTE_SWEEP_REPORT")
	if path != "" {
		var err error
		partial, err = os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer partial.Close()
		fmt.Fprintln(partial, "| Scale | Surface | Registration | Cache | Reads | Writes | Write transactions | SQL rows | DB time | Status | Issue |")
		fmt.Fprintln(partial, "|---|---|---|---|---:|---:|---:|---:|---:|---:|---|")
	}
	var reportMu sync.Mutex
	replay := func(t *testing.T, name string, scale perfharness.Scale) perfharness.SweepResults {
		var results perfharness.SweepResults
		progress := func(key perfharness.SweepKey, sample perfharness.SweepSample) {
			if partial == nil {
				return
			}
			reportMu.Lock()
			defer reportMu.Unlock()
			rec := sample.Trace
			note := strings.ReplaceAll(strings.TrimSpace(sample.Issue+" "+sample.Skip), "|", "\\|")
			if _, err := fmt.Fprintf(partial, "| %s | %s | %s %s | %s | %d | %d | %d | %d | %s | %d | %s |\n",
				name, key.Surface, key.Method, strings.ReplaceAll(key.Pattern, "|", "\\|"), key.Phase,
				rec.Reads, rec.Writes, rec.WriteTransactions, rec.Rows, rec.DBTime, sample.Status, note); err != nil {
				t.Error(err)
			}
		}
		runPerfScale(t, "route_"+name, scale, false, func(ctx context.Context, initial *App, opts Options, viewers []perfharness.Viewer, _ string) {
			results = replayScalingRoutes(t, ctx, initial, opts, viewers, progress)
		})
		return results
	}
	large.Viewers = 10 * small.Viewers
	var s, l perfharness.SweepResults
	t.Run("scales", func(t *testing.T) {
		t.Run("small", func(t *testing.T) {
			t.Parallel()
			s = replay(t, "small", small)
		})
		t.Run("large", func(t *testing.T) {
			t.Parallel()
			l = replay(t, "large", large)
		})
	})
	var report bytes.Buffer
	n := perfharness.CompareRouteSweep(&report, s, l)
	t.Log("\n" + report.String())
	if path != "" {
		if err := os.WriteFile(path, report.Bytes(), 0o644); err != nil {
			t.Error(err)
		}
	}
	if n != 0 {
		t.Errorf("%d route/cache pairs failed the scaling sweep", n)
	}
}

func seedRouteSweep(ctx context.Context, db *sql.DB) error {
	if err := seedPerfMatrixCatalogue(ctx, db, false, false); err != nil {
		return err
	}
	if err := seedPerfMatrixPlaylistCoverage(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := seedPerfMatrixLive(ctx, tx, perfGateNow()); err != nil {
		return err
	}
	at := perfGateNow().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO stats_plays
		(id,user_id,rating_key,username,title,platform,device,decision,started,updated,ended,watched_ms,bytes,completed)
		SELECT 'route-sweep-play',u.id,t.key,u.username,t.title,'plex','Sweep fixture','direct',?,?,?,60000,1024,1
		FROM auth_users u CROSS JOIN (SELECT key,title FROM catalog_titles WHERE type='movie' AND adult=0 ORDER BY key LIMIT 1) t
		WHERE u.is_owner=1`, at-60, at, at); err != nil {
		return err
	}
	return tx.Commit()
}

func replayScalingRoutes(t *testing.T, ctx context.Context, initial *App, opts Options, viewers []perfharness.Viewer, progress func(perfharness.SweepKey, perfharness.SweepSample)) perfharness.SweepResults {
	t.Helper()
	current := initial
	var active atomic.Pointer[App]
	active.Store(current)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("X-Api-Key") == "route-sweep-arr" {
			switch r.URL.Path {
			case "/fixture-arr/api/v3/rootfolder":
				_, _ = w.Write([]byte(`[{"id":1,"path":"/fixture/movies"}]`))
				return
			case "/fixture-arr/api/v3/qualityprofile":
				_, _ = w.Write([]byte(`[{"id":1,"name":"Fixture quality"}]`))
				return
			case "/fixture-arr/api/v3/tag", "/fixture-arr/api/v3/movie":
				_, _ = w.Write([]byte(`[]`))
				return
			}
		}
		active.Load().Handler().ServeHTTP(w, r)
	}))
	defer func() {
		server.Close()
		current.Close()
	}()
	recent := map[string]perfharness.TraceRecord{}
	start := func(a *App) {
		a.catalog.FreezeCacheMinute()
		a.frontends.start(ctx, server.Listener.Addr())
		a.perf.mu.Lock()
		a.perf.asyncTrace = true
		a.perf.sweepCollect = true
		a.perf.sweepSettle = func(context.Context) bool {
			return a.quiesce(ctx, 3*time.Second)
		}
		a.perf.sweepTrace = func(rec PerfTraceRecord) {
			recent[rec.Tag] = perfharness.TraceRecord{
				Route: rec.Route, Unsettled: rec.Unsettled, Tag: rec.Tag, Method: rec.Method,
				Status: rec.Status, Reads: rec.Reads, Writes: rec.Writes,
				WriteTransactions: rec.WriteTransactions, Rows: rec.Rows, DBTime: rec.DBTime,
			}
		}
		a.perf.mu.Unlock()
	}
	start(current)
	mcpArgs, err := seedRouteSweepMCP(ctx, current, viewers, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedRouteSweepApp(ctx, current, viewers[0]); err != nil {
		t.Fatal(err)
	}
	port := server.Listener.Addr().(*net.TCPAddr).Port
	runner := perfharness.NewRunner(port, true, viewers)
	defer runner.Close()
	runner.SetRequestTime(perfGateNow())
	runner.SetTimeout(8 * time.Second)
	runner.SetBefore(func(_ context.Context, _, _, _ string) { current.perf.waitTraces() })
	inventory := perfMatrixInventory(t, current, map[string]bool{
		"plex": true, "jellyfin": true, "emby": true, "vela": true, "console": true,
	}, nil)
	if current.extendRT == nil || current.extendRT.tools == nil {
		t.Fatal("MCP tools are unavailable")
	}
	var readTools []perfharness.SweepTool
	for _, tool := range current.extendRT.tools.Visible(ctx, tools.Principal{
		ViewerID: viewers[0].ID, IsOwner: true, Surface: "mcp", Scopes: []string{"read"},
	}) {
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		readTools = append(readTools, perfharness.SweepTool{Name: tool.Name, Schema: schema, FixtureArgs: mcpArgs[tool.Name]})
	}
	if len(readTools) == 0 {
		t.Fatal("MCP read tool inventory is empty")
	}
	var snapshot func() error
	cold := func() error {
		current.perf.waitTraces()
		if snapshot == nil {
			if !current.quiesce(ctx, 15*time.Second) {
				return fmt.Errorf("fixture background work did not settle")
			}
			database := current.cfg.Read().Database.URL
			if os.Getenv(PerfGatePGEnv) == "" {
				var busy, log, checkpointed int
				if err := current.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &checkpointed); err != nil {
					return err
				}
				if busy != 0 {
					return fmt.Errorf("fixture WAL checkpoint did not finish")
				}
			}
			current.Close()
			var err error
			snapshot, err = routeSweepSnapshot(t, ctx, opts.DataDir, database)
			if err != nil {
				return err
			}
		} else {
			current.Close()
		}
		if err := snapshot(); err != nil {
			return err
		}
		next, err := New(ctx, opts)
		if err != nil {
			return err
		}
		current = next
		start(current)
		if !current.quiesce(ctx, 5*time.Second) {
			return fmt.Errorf("cold fixture startup did not settle")
		}
		active.Store(current)
		return nil
	}
	results, err := runner.SweepRoutes(ctx, viewers[0], inventory, routeSweepSkips(), readTools, cold, func(tag string) perfharness.TraceRecord {
		current.perf.waitTraces()
		rec := recent[tag]
		clear(recent)
		return rec
	}, progress)
	if err != nil {
		t.Error(err)
	}
	if len(results) == 0 {
		t.Error("empty route scaling sweep")
	}
	return results
}

func routeSweepSnapshot(t *testing.T, ctx context.Context, dir, database string) (func() error, error) {
	if os.Getenv(PerfGatePGEnv) == "" {
		live := filepath.Join(dir, "ether.db")
		pristine := filepath.Join(dir, "route-sweep-pristine.db")
		if err := os.Rename(live, pristine); err != nil {
			return nil, err
		}
		return func() error {
			for _, path := range []string{live, live + "-wal", live + "-shm"} {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			return cloneFile(pristine, live)
		}, nil
	}
	u, err := url.Parse(database)
	if err != nil {
		return nil, err
	}
	name := strings.TrimPrefix(u.Path, "/")
	// perfGatePostgres generated this identifier for the sweep. Never
	// replace a database selected by unrelated process configuration.
	if !strings.HasPrefix(name, "ether_gate_route_") || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_0123456789") != "" {
		return nil, fmt.Errorf("unexpected sweep database name")
	}
	template := name + "_pristine"
	admin, err := sql.Open(store.PostgresDriverName, os.Getenv(PerfGatePGEnv))
	if err != nil {
		return nil, err
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+template+" TEMPLATE "+name); err != nil {
		admin.Close()
		return nil, err
	}
	t.Cleanup(func() {
		defer admin.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP DATABASE IF EXISTS "+template); err != nil {
			t.Error(err)
		}
	})
	return func() error {
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+name); err != nil {
			return err
		}
		_, err := admin.ExecContext(ctx, "CREATE DATABASE "+name+" TEMPLATE "+template)
		return err
	}, nil
}

func seedRouteSweepMCP(ctx context.Context, a *App, viewers []perfharness.Viewer, fixtureURL string) (map[string]json.RawMessage, error) {
	var contactID int64
	for _, viewer := range viewers {
		if !viewer.Owner {
			contactID = viewer.ID
			break
		}
	}
	if contactID == 0 {
		return nil, fmt.Errorf("MCP sweep requires a non-owner viewer")
	}

	const directoryID = "community.example.matrixdirectory"
	const directoryManifest = `{
		"id":"community.example.matrixdirectory","name":"Fixture directory","version":"1.0.0",
		"ether":{"protocol":1,"kind":"integration","summary":"Finds local fixture accounts",
			"runtime":{"kind":"hosted","entry":"plugin.js"},"capabilities":["sign_in"],
			"contributes":{"integration":{"category":"automation","adds":["Finds fixture accounts"],"connect":"none"}}}
	}`
	const directoryScript = `function handle(req) {
		if (req.path === "/ether/sign-in/find") {
			return {status:200, body:{active:req.body.username === "fixture-viewer", externalId:"fixture-viewer", displayName:"Fixture Viewer"}};
		}
		return {status:200, body:{status:"ok"}};
	}`
	mgr := a.pluginsRT.mgr
	preview, err := mgr.PreviewInstall(ctx, plugins.Source{
		Kind: "studio", Manifest: []byte(directoryManifest),
		Files: map[string][]byte{"plugin.js": []byte(directoryScript)},
	})
	if err != nil {
		return nil, err
	}
	if _, err := mgr.Install(ctx, preview, plugins.InstallOptions{AcceptAddedPermissions: true}); err != nil {
		return nil, err
	}
	if err := a.cfg.Update(func(c *config.Config) error {
		c.SignInProviders = append(c.SignInProviders, config.SignInProvider{PluginID: directoryID})
		c.ArrIntegrations = append(c.ArrIntegrations, config.ArrIntegration{
			ID: "route-sweep", Kind: "radarr", Name: "Fixture Radarr",
			URL: fixtureURL + "/fixture-arr", APIKey: "route-sweep-arr",
		})
		return nil
	}); err != nil {
		return nil, err
	}

	now := perfGateNow().Unix()
	movie := core.MovieKey(1)
	var historyID, collectionID int64
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `INSERT INTO resolver_history(resolved_at,rating_key,title_name,release_id,release_name,candidates,trace)
		VALUES(?,?,'Fixture movie','fixture-release','Fixture release',1,?) RETURNING id`, now, movie,
		`{"candidates":[{"releaseId":"fixture-release","name":"Fixture release","score":90}]}`).Scan(&historyID); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `INSERT INTO collections_specs(spec_json,created_at,updated_at,last_built_at,item_count,build_hash)
		VALUES(?,?,?,?,1,'route-sweep') RETURNING id`,
		fmt.Sprintf(`{"name":"Fixture MCP collection","mediaType":"movie","sources":[{"kind":"titles","keys":[%q]}]}`, fmt.Sprint(movie)),
		now, now, now).Scan(&collectionID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO collections_members(spec_id,pos,key,shared) VALUES(?,0,?,1)`, collectionID, movie); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	ranker, err := studio.Scaffold(studio.ScaffoldRequest{ID: "community.example.matrixranker", Name: "Fixture ranker"})
	if err != nil {
		return nil, err
	}
	const sportsID = "community.example.matrixsports"
	viewSpec := json.RawMessage(`{"specVersion":1,"layout":"list","header":[{"kind":"page-header","title":"Fixture overview"}],"body":[{"kind":"stat-tile","iconKey":"check","accent":"teal","label":"Matched","value":"1"}]}`)
	args := map[string]map[string]any{
		"viewspec_validate":     {"spec": viewSpec},
		"viewspec_render":       {"spec": viewSpec, "data": map[string]any{"count": 1}},
		"viewer_contact_get":    {"viewerId": contactID},
		"viewer_directory_find": {"pluginId": directoryID, "username": "fixture-viewer"},
		"plugin_scaffold":       {"id": ranker.Manifest.ID, "name": ranker.Manifest.Name},
		"plugin_check":          {"manifest": ranker.Manifest, "files": ranker.Files},
		"plugin_replay":         {"kind": "ranking", "devInstance": map[string]any{"manifest": ranker.Manifest, "files": ranker.Files}},
		"resolve_trace":         {"historyId": historyID},
		"collection_preview":    {"collectionKey": fmt.Sprint(core.SmartKey(collectionID)), "limit": 10},
		"livetv_look_draft":     {"look": json.RawMessage(`{"name":"Fixture style","scenes":[]}`)},
		"audit_log_list":        {"limit": 10},
		"arr_options":           {"connection": "route-sweep"},
		"plugin_health":         {"pluginId": sportsID},
		"plugin_shadow_report":  {"plugin": sportsID, "limit": 10},
	}
	out := make(map[string]json.RawMessage, len(args))
	for tool, input := range args {
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, fmt.Errorf("MCP fixture for %s: %w", tool, err)
		}
		out[tool] = encoded
	}
	return out, nil
}

func seedRouteSweepApp(ctx context.Context, a *App, viewer perfharness.Viewer) error {
	var poster bytes.Buffer
	if err := jpeg.Encode(&poster, image.NewRGBA(image.Rect(0, 0, 10, 16)), nil); err != nil {
		return err
	}
	for _, key := range []string{"original/p.jpg", "w500/p.jpg", "w185/p.jpg", "original/b.jpg"} {
		if _, _, err := a.images.GetLoaded(ctx, key, func(context.Context) ([]byte, string, error) {
			return poster.Bytes(), "image/jpeg", nil
		}); err != nil {
			return err
		}
	}
	for _, seed := range []func(context.Context, *App) error{
		seedPerfMatrixBranding, seedPerfMatrixCollectionRow, installPerfMatrixSports,
		seedPerfMatrixConsoleAPIKey,
	} {
		if err := seed(ctx, a); err != nil {
			return err
		}
	}
	if err := seedPerfMatrixSkins(ctx, a, poster.Bytes()); err != nil {
		return err
	}
	if err := installPerfMatrixVelaCatalogue(ctx, a, viewer, poster.Bytes()); err != nil {
		return err
	}
	if err := installPerfMatrixMediaBrowserMusic(ctx, a, viewer); err != nil {
		return err
	}
	return a.registrar.RefreshOwner(ctx)
}

func routeSweepSkips() map[perfharness.MatrixRouteKey]string {
	// Share the explicit inventory exemptions for provider dependencies,
	// sessions and dispatcher mounts with the route matrix.
	skips := matrixRouteExceptions()
	for _, entry := range []struct{ surface, path string }{
		{"console", "/ether/api/stream"},
		{"vela", "/vela/v0/events"},
		{"vela", "/vela/v0/live/stream"},
		{"vela", "/vela/v0/sessions/{id}/events"},
	} {
		skips[perfharness.MatrixRouteKey{Surface: entry.surface, Method: "*", Pattern: entry.path}] = "open event stream requires an event producer and a streaming scenario"
	}
	skips[perfharness.MatrixRouteKey{Surface: "vela", Method: "*", Pattern: "/vela/v0/search/updates"}] = "requires an in-memory search turn created by the initiating POST"
	// These route outputs need a session or a provider-produced file.
	for _, path := range []string{
		"/vela/v0/disc-sessions/{id}/state",
		"/vela/v0/disc-sessions/{id}/assets/{asset}",
		"/vela/v0/download/{ticket}/subtitles/{track}",
		"/vela/v0/downloads/{job}",
	} {
		skips[perfharness.MatrixRouteKey{Surface: "vela", Method: "*", Pattern: path}] = "requires a resolved media asset or playback session"
	}
	return skips
}
