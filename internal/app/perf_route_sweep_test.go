package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/agent/tools"
	"github.com/braedonsaunders/ether/internal/perfharness"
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
	replay := func(name string, scale perfharness.Scale) perfharness.SweepResults {
		var results perfharness.SweepResults
		runPerfScale(t, "route-"+name, scale, false, func(ctx context.Context, initial *App, opts Options, viewers []perfharness.Viewer, trace string) {
			results = replayScalingRoutes(t, ctx, initial, opts, viewers, trace)
		})
		return results
	}
	// Scale viewers as well as titles, episodes and plugin items. Keep the
	// owner and the restricted viewer in both fixtures and drive the same
	// owner credential on both sides.
	large.Viewers = 10 * small.Viewers
	s, l := replay("small", small), replay("large", large)
	var report bytes.Buffer
	n := perfharness.CompareRouteSweep(&report, s, l)
	t.Log("\n" + report.String())
	if path := os.Getenv("ETHER_ROUTE_SWEEP_REPORT"); path != "" {
		if err := os.WriteFile(path, report.Bytes(), 0o644); err != nil {
			t.Error(err)
		}
	}
	if n != 0 {
		t.Errorf("%d route/cache pairs failed the scaling sweep", n)
	}
}

func seedRouteSweep(ctx context.Context, db *sql.DB) error {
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
	return tx.Commit()
}

func replayScalingRoutes(t *testing.T, ctx context.Context, initial *App, opts Options, viewers []perfharness.Viewer, trace string) perfharness.SweepResults {
	t.Helper()
	current := initial
	var active atomic.Pointer[App]
	active.Store(current)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Load().Handler().ServeHTTP(w, r)
	}))
	defer func() {
		server.Close()
		current.Close()
	}()
	start := func(a *App) {
		a.catalog.FreezeCacheMinute()
		a.frontends.start(ctx, server.Listener.Addr())
		a.perf.mu.Lock()
		a.perf.asyncTrace = true
		a.perf.settleTrace = func(context.Context) {
			if !a.quiesce(ctx, 10*time.Second) {
				t.Error("route sweep: work did not settle before taking the trace")
			}
		}
		a.perf.mu.Unlock()
	}
	start(current)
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
		readTools = append(readTools, perfharness.SweepTool{Name: tool.Name, Schema: schema})
	}
	if len(readTools) == 0 {
		t.Fatal("MCP read tool inventory is empty")
	}
	cold := func() error {
		// Auth credentials and fixture IDs persist in the disposable DB.
		// Recreate every serving cache before a route's first request, then
		// repeat that same request against the same instance for warm work.
		current.perf.waitTraces()
		current.Close()
		next, err := New(ctx, opts)
		if err != nil {
			return err
		}
		current = next
		start(current)
		active.Store(current)
		return nil
	}
	results, tags, err := runner.SweepRoutes(ctx, viewers[0], inventory, routeSweepSkips(), readTools, cold)
	current.perf.waitTraces()
	if err != nil {
		t.Error(err)
	}
	traces, _, err := perfharness.ReadTrace(trace)
	if err != nil {
		t.Error(err)
	}
	results.AttachTraces(tags, traces)
	if len(results) == 0 {
		t.Error("empty route scaling sweep")
	}
	return results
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
