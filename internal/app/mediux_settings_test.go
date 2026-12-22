package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/mediux"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/store"
)

type mediuxSettingsTransport struct {
	poster  []byte
	movieID int64
	calls   atomic.Int32
	block   atomic.Bool
	started chan struct{}
}

func (f *mediuxSettingsTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	header := make(http.Header)
	var body io.Reader
	switch r.URL.Host + r.URL.Path {
	case mediux.APIHost + "/movie-set/" + routeSweepMediUXSetID:
		if f.block.Load() {
			close(f.started)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		header.Set("Content-Type", "application/json")
		body = strings.NewReader(fmt.Sprintf(`{"data":{"kind":"movieSet",%s,"movie":{"id":%d,"title":"Local test movie","poster":{"id":%q,"extension":"jpg","language":"en"}}}}`,
			routeSweepMediUXHeader, f.movieID, routeSweepMediUXPosterID))
	case mediux.ImageHost + "/assets/original/" + routeSweepMediUXPosterID + ".jpg":
		header.Set("Content-Type", "image/jpeg")
		body = bytes.NewReader(f.poster)
	default:
		return nil, fmt.Errorf("unexpected MediUX request to %s", r.URL)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(body)}, nil
}

func TestMediUXIntegrationPausesRemoteWorkAndRetainsArtwork(t *testing.T) {
	if dsn, ok := store.NewTestPostgresTarget(t); ok {
		t.Setenv(config.DatabaseURLEnv, dsn)
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	transport := &mediuxSettingsTransport{poster: jpg.Bytes(), movieID: 91342, started: make(chan struct{})}
	a := setupTestAppConfigured(t, true, Options{fixtureMediUXTransport: transport}, func(cfg *config.Config) {
		cfg.Catalog.TMDBDisabled = true
	})
	ctx := t.Context()
	if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
		t.Fatal(err)
	}
	key := core.MovieKey(transport.movieID)
	title := core.Title{Key: key, Type: core.TypeMovie, Title: "Local test movie", IDs: core.IDs{TMDB: transport.movieID}, Released: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := a.catalog.UpsertTitle(ctx, title, true); err != nil {
		t.Fatal(err)
	}

	request := func(method, path, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/ether/api"+path, strings.NewReader(body)).WithContext(ctx)
		req.RemoteAddr = "127.0.0.1:1000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Ether-Admin-Token", "test-owner")
		req.Header.Set("X-Ether-Request", "1")
		out := httptest.NewRecorder()
		a.Handler().ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, out.Code, status, out.Body)
		}
		return out.Body.Bytes()
	}
	assertSection := func(raw []byte, disabled bool) {
		t.Helper()
		var doc struct {
			Section string
			Value   struct{ Disabled *bool }
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.Section != "mediux" || doc.Value.Disabled == nil || *doc.Value.Disabled != disabled {
			t.Fatalf("want MediUX disabled=%t, got %s (decode %v)", disabled, raw, err)
		}
	}
	toggle := func(disabled bool) {
		t.Helper()
		assertSection(request(http.MethodPut, "/config/mediux", fmt.Sprintf(`{"disabled":%t}`, disabled), http.StatusOK), disabled)
	}
	assertSection(request(http.MethodGet, "/config/mediux", "", http.StatusOK), false)
	var cfg struct {
		Config struct{ MediUX struct{ Disabled *bool } }
	}
	if err := json.Unmarshal(request(http.MethodGet, "/config", "", http.StatusOK), &cfg); err != nil || cfg.Config.MediUX.Disabled == nil || *cfg.Config.MediUX.Disabled {
		t.Fatalf("MediUX must default on: %+v, %v", cfg.Config.MediUX, err)
	}

	const root = "/artwork/mediux"
	previewBody := fmt.Sprintf(`{"input":%q,"setType":"movie","targetKey":%q}`, routeSweepMediUXSetID, key.String())
	var preview struct {
		PreviewID string
		Assets    []struct{ ID string }
	}
	if err := json.Unmarshal(request(http.MethodPost, root+"/preview", previewBody, http.StatusOK), &preview); err != nil || preview.PreviewID == "" || len(preview.Assets) != 1 {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	applyBody := fmt.Sprintf(`{"previewId":%q,"assetIds":[%q],"autoSync":true}`, preview.PreviewID, preview.Assets[0].ID)
	request(http.MethodPost, root+"/apply", applyBody, http.StatusOK)
	appPath := root + "/applications/" + preview.PreviewID
	if _, err := a.db.ExecContext(ctx, `UPDATE artwork_mediux_application SET next_sync=1 WHERE id=?`, preview.PreviewID); err != nil {
		t.Fatal(err)
	}
	m := a.mediuxArtwork().(*ownerMediUX)
	toggle(true)
	assertSection(request(http.MethodGet, "/config/mediux", "", http.StatusOK), true)
	var legacy struct{ Config map[string]json.RawMessage }
	if err := json.Unmarshal(request(http.MethodGet, "/config", "", http.StatusOK), &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy.Config, "mediux")
	legacyBody, err := json.Marshal(legacy.Config)
	if err != nil {
		t.Fatal(err)
	}
	request(http.MethodPut, "/config", string(legacyBody), http.StatusOK)
	assertSection(request(http.MethodGet, "/config/mediux", "", http.StatusOK), true)
	calls := transport.calls.Load()
	m.syncDue(ctx)
	var due int64
	if err := a.db.QueryRowContext(ctx, `SELECT next_sync FROM artwork_mediux_application WHERE id=?`, preview.PreviewID).Scan(&due); err != nil || due != 1 {
		t.Fatalf("paused worker claimed the application: %d, %v", due, err)
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, root + "/sets?targetKey=" + key.String(), ""},
		{http.MethodPost, root + "/preview", previewBody},
		{http.MethodPost, root + "/apply", applyBody},
		{http.MethodPost, appPath + "/sync", ""},
		{http.MethodGet, root + "/previews/" + preview.PreviewID + "/images/" + preview.Assets[0].ID, ""},
		{http.MethodGet, root + "/thumbnails/movie/" + routeSweepMediUXSetID, ""},
	} {
		if raw := request(tc.method, tc.path, tc.body, http.StatusConflict); !bytes.Contains(raw, []byte(`"code":"disabled"`)) {
			t.Fatalf("%s %s did not report disabled: %s", tc.method, tc.path, raw)
		}
	}
	if transport.calls.Load() != calls {
		t.Fatal("disabled operation contacted MediUX")
	}
	assertPoster := func() {
		t.Helper()
		stored, err := a.catalog.CachedGet(ctx, key)
		if err != nil || stored == nil {
			t.Fatalf("read fixture title: %v", err)
		}
		data, ct, err := a.artwork.ReadTitleOwnerArtwork(ctx, stored, frontend.ImagePoster)
		if err != nil || ct != "image/jpeg" || !bytes.Equal(data, jpg.Bytes()) {
			t.Fatalf("applied poster changed: type %s, %d bytes, %v", ct, len(data), err)
		}
	}
	assertPoster()
	if raw := request(http.MethodGet, root+"/applications?targetKey="+key.String(), "", http.StatusOK); !bytes.Contains(raw, []byte(`"autoSync":true`)) {
		t.Fatalf("pausing changed application preferences: %s", raw)
	}

	// Give the background job a fresh API client so it exercises cancellation
	// at the transport even if the preview already cached the same set.
	toggle(false)
	m.client = mediux.NewWithTransport(transport)
	transport.block.Store(true)
	jobCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); m.syncDue(jobCtx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-transport.started:
	case <-jobCtx.Done():
		t.Fatal("re-enabled worker did not pick up the saved application")
	}
	toggle(true)
	select {
	case <-done:
		if jobCtx.Err() != nil {
			t.Fatal("provider request stopped only after its deadline")
		}
	case <-jobCtx.Done():
		t.Fatal("turning MediUX off did not cancel the active provider request")
	}
	assertPoster()
	request(http.MethodPatch, appPath, `{"skipTitleOverlays":true}`, http.StatusOK)
	request(http.MethodPost, appPath+"/revert", `{}`, http.StatusOK)
}
