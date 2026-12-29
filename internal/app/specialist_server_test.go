package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterconfig"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/plextv"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestServerRoleConstructionBoundary(t *testing.T) {
	a := testSpecialistServer(t)
	if a.frontends == nil || a.frontends.broker == nil || a.brokerPlayback == nil || a.brokerTranscoder == nil || a.registrar == nil || a.handler == nil {
		t.Fatal("real server dependencies missing")
	}
	if a.fetcher != nil || a.engine != nil || a.cache != nil || a.indexers != nil || a.debrid != nil || a.media != nil || a.transcoder != nil || a.deployment.encoder != nil {
		t.Fatal("server constructed source transport or encoder")
	}
	if !a.deployment.playback.Ready() {
		t.Fatal("broker delivery binding missing")
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "http://localhost:32400/ether/api/bootstrap", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	a.handler.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("owner console bootstrap unavailable: %d", response.Code)
	}
	if sessions := (ownerPlayback{Playback: a.playback, app: a}).Sessions(context.Background()); len(sessions) != 0 {
		t.Fatal("unexpected fresh server sessions")
	}
	_ = a.overlayFacts(context.Background(), &core.User{ID: 1}, &core.Title{Key: core.MovieKey(1), Type: core.TypeMovie}, false, true)
	if a.privateServicesReady() {
		t.Fatal("public server ready before listener installation")
	}
	if a.privateProtocol() != 0 {
		t.Fatal("constructed graph advertised before listeners")
	}
}

func testSpecialistServer(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cfg.Close() })
	ca, key := privateIssuerFiles(t, dir)
	a := &App{opts: Options{DataDir: dir}, cfg: cfg, db: store.OpenTest(t), log: slog.New(slog.NewTextHandler(io.Discard, nil)), deployment: &deploymentRuntime{settings: clusterconfig.Deployment{Roles: config.NodeRoles{config.RoleServer}, LedgerCapacity: 4096, Capacity: 1, ClockBoundKnown: true, CAFile: ca, CAKeyFile: key, RootsFile: ca, InternalAddress: "https://127.0.0.1:32401"}}}
	a.perf = newPerfObserver(a.log)
	a.closers = append(a.closers, a.perf.close)
	if err = a.buildCluster(store.SQLite); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if err = a.buildServerRole(context.Background(), cfg.Read()); err != nil {
		t.Fatal(err)
	}
	return a
}

type specialistFilm struct{ *activityPlayback }

func (p specialistFilm) Prepare(ctx context.Context, u *core.User, k core.RatingKey, c core.ClientCaps) (*core.PlaySession, error) {
	ps, err := p.activityPlayback.Prepare(ctx, u, k, c)
	ps.Resolution = &core.Resolution{Title: k, Release: core.Release{ID: "file-1"}}
	ps.PreparedOnly = true
	ps.Info = core.MediaInfo{Container: "mkv", Duration: time.Hour, Size: 1500000000, BitrateKbps: 3000, Streams: []core.StreamInfo{{Type: "video", Codec: "h264", Width: 1280, Height: 720}, {Type: "audio", Index: 1, Codec: "aac", Channels: 2}}}
	return ps, err
}

func TestSpecialistPlexConversion(t *testing.T) {
	ctx := t.Context()
	a := testSpecialistServer(t)
	if err := a.users.SetOwner(ctx, plextv.Account{ID: 42, Username: "owner"}, "test-owner"); err != nil {
		t.Fatal(err)
	}
	local, err := identity.NewLocal(a.db)
	if err != nil {
		t.Fatal(err)
	}
	id, err := local.CreateViewer(ctx, "living-room", "password-1234")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.users.RefreshViewers(ctx); err != nil {
		t.Fatal(err)
	}
	if err = a.frontends.control.PutSettings(ctx, "plex", frontend.Settings{"viewerId": float64(id)}); err != nil {
		t.Fatal(err)
	}
	title := core.Title{Popularity: 100, VoteCount: 10000, Key: core.MovieKey(999), Type: core.TypeMovie, IDs: core.IDs{TMDB: 999}, Title: "Test Movie", Year: 2000, ContentRating: "PG-13", Released: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err = a.catalog.UpsertTitle(ctx, title, true); err != nil {
		t.Fatal(err)
	}
	a.brokerPlayback = specialistFilm{&activityPlayback{entries: map[string]*core.PlaySession{}}}
	original := a.deployment
	// This isolated source fixture needs no second binding of the private delivery handlers.
	a.deployment = nil
	rt, err := newFrontendRuntime(a, a.cfg.Read())
	a.deployment = original
	if err != nil {
		t.Fatal(err)
	}
	defer rt.close()
	for _, available := range []bool{true, false} {
		a.clusterVideo.Store(available)

		req := httptest.NewRequest("GET", fmt.Sprintf("/video/:/transcode/universal/decision?path=/library/metadata/%d&directPlay=0&directStream=0&maxVideoBitrate=500&protocol=hls&mediaIndex=0&partIndex=0&videoResolution=640x360&videoQuality=60&location=lan&hasMDE=1&session=spec%v", title.Key, available), nil)
		req.Host = "192.168.1.2:32400"
		req.RemoteAddr = "192.168.1.20:5000"
		req.Header.Set("X-Plex-Client-Identifier", fmt.Sprint("lan-tv-", available))
		req.Header.Set("X-Plex-Product", "Plex Web")
		req.Header.Set("X-Plex-Platform", "Chrome")
		req.Header.Set("X-Plex-Version", "4.156.0")
		rec := httptest.NewRecorder()
		rt.plexHandler().ServeHTTP(rec, req)
		want := "Conversion OK"
		if !available {
			want = "No video converter is available"
		}
		if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(want)) {
			t.Errorf("worker available=%v, got %d %s", available, rec.Code, rec.Body.String())
		}
	}
}
