package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/frontendtest"
	"github.com/braedonsaunders/ether/internal/frontends/vela"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/perfharness"
	"github.com/braedonsaunders/ether/internal/store"
)

// TestSparseLibraryRecommendedPerformance replays Vela Recommended in-process
// on the perf harness catalogue. Run with ETHER_PERF_SPARSE_LIBRARY=1.
func TestSparseLibraryRecommendedPerformance(t *testing.T) {
	if os.Getenv("ETHER_PERF_SPARSE_LIBRARY") != "1" {
		t.Skip("set ETHER_PERF_SPARSE_LIBRARY=1 to run the sparse library fixture")
	}
	ctx, now := t.Context(), perfGateNow()
	dir := t.TempDir()
	cfg, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.SetupComplete = true
		c.Transcode.FFmpegPath = "/not-installed/ffmpeg"
		c.Frontends = map[string]config.Frontend{"vela": {Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	scale := perfharness.LargeScale
	scale.PluginItems, scale.HistoryPerViewer = 0, 500
	if err := perfharness.Generate(ctx, db, scale, now); err != nil {
		db.Close()
		t.Fatal(err)
	}
	// Spread the rule matches through the film catalogue (1,000 in 250,000).
	if _, err := db.ExecContext(ctx, `INSERT INTO catalog_keywords(key,keyword)
		SELECT key,'sparse-fixture' FROM catalog_titles WHERE type='movie' AND tmdb_id%250=0`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := perfharness.MintCredentials(ctx, db, 2); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	a, err := New(ctx, Options{DataDir: dir, CatalogNow: perfGateNow, fixtureNow: perfGateNow, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	a.catalog.FreezeCacheMinute()
	lib, err := a.libraries.Create(ctx, "Sparse movies", core.TypeMovie, []core.LibraryExclusion{
		{Name: "Matched movies", Action: "show", Match: "all", MediaType: "movie",
			Rules: []core.CollectionRule{{Field: "keyword", Op: "in", Value: json.RawMessage(`["sparse-fixture"]`)}}},
	}, "hide", core.Presentations{Vela: &core.VelaPresentation{Type: "movies"}})
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := a.users.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.personalize.Rebuild(ctx, viewer); err != nil {
		t.Fatal(err)
	}
	grants, err := identity.NewGrants(a.db, a.users, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := (vela.Frontend{DB: a.db, ReplayKey: make([]byte, 32)}).Mount(ctx, frontend.Host{
		Experience: a.frontends.velaExperience, Identity: surfaceIdentity{surface: "vela", grants: grants}, Sessions: frontendtest.Sessions{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close(ctx)
	t.Logf("%d catalogue rows, 1,000 sparse members", scale.Rows())
	for i, phase := range []string{"cold", "warm 1", "warm 2"} {
		// An independent device and grant bypass the protocol's own response
		// cache so each sample reaches the shared recommendation source.
		device := core.Device{ID: "sparse-perf-" + strconv.Itoa(i), Product: "Vela", Platform: "Web"}
		token, err := grants.Issue(ctx, viewer.ID, nil, "vela", device)
		if err != nil {
			t.Fatal(err)
		}
		reqCtx, stats := store.WithQueryStats(ctx)
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/vela/v0/libraries/%d/rows?limit=30", lib.ID), nil).WithContext(reqCtx)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Vela-Device-Id", device.ID)
		req.Header.Set("X-Vela-Platform", device.Platform)
		w := httptest.NewRecorder()
		start := time.Now()
		instance.Handler().ServeHTTP(w, req)
		elapsed := time.Since(start)
		var page struct {
			Items []struct{ Items []json.RawMessage }
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) == 0 {
			t.Fatalf("%s: %d %s", phase, w.Code, w.Body)
		}
		browses := int64(0)
		for _, statement := range stats.Statements() {
			if strings.Contains(statement.SQL, "AS page_key") && strings.Contains(statement.SQL, "catalog_keywords") {
				browses += statement.Count
			}
		}
		cards := 0
		for _, row := range page.Items {
			cards += len(row.Items)
		}
		t.Logf("%s: %s request, %s DB, %d queries, %d rows read, %d scoped page statements, %d rows and %d cards returned",
			phase, elapsed, stats.DBTime(), stats.Queries(), stats.Rows(), browses, len(page.Items), cards)
		if i > 0 && browses != 0 {
			t.Errorf("%s ran %d scoped page queries", phase, browses)
		}
		if cards == 0 || !bytes.Contains(w.Body.Bytes(), []byte("Recently Added")) {
			t.Errorf("%s did not serve populated recommendations", phase)
		}
	}
}
