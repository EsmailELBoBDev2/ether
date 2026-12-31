package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	_ "github.com/braedonsaunders/ether/internal/cluster"
	_ "github.com/braedonsaunders/ether/internal/clusterplayback"
	"github.com/braedonsaunders/ether/internal/clusterplayback/playstate"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

type plainSeal struct{}

func (plainSeal) Seal(_ string, raw []byte) (string, error)      { return string(raw), nil }
func (plainSeal) Unseal(_ string, sealed string) ([]byte, error) { return []byte(sealed), nil }

// A play that is recorded is never "not found" to its app, however its record
// waits or moves while another server restores it.
func TestRecordedPlayIsAskedForAgain(t *testing.T) {
	url := os.Getenv(store.TestPostgresEnv)
	if url == "" {
		t.Skip("set " + store.TestPostgresEnv + " to run PostgreSQL tests")
	}
	ctx := t.Context()
	db, err := store.OpenTestPostgres(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	later := now.Add(time.Hour).UnixMilli()
	exec(`INSERT INTO cluster_nodes(id,name,started_at,last_seen,incarnation,caps) VALUES('door','door',?,?,'boot','{"playTakeover":true}')`, now.UnixMilli(), now.UnixMilli())
	plays := playstate.New(db, plainSeal{}, "door", "boot")
	t.Cleanup(plays.Close)
	plays.SetEnabled(true)

	// The viewer is looked up between the restore's first look at a record
	// and its wait for the lease.
	var meanwhile func()
	active := func(_ context.Context, id int64) (*core.Viewer, error) {
		if run := meanwhile; run != nil {
			meanwhile = nil
			run()
		}
		return &core.Viewer{ID: id}, nil
	}
	events := NewEventBus(nil, active)
	t.Cleanup(events.Close)
	b, err := NewBroker(BrokerDeps{SurfacePolicy: testSessionPolicy, Live: &fakeLive{}, Events: events, Plays: plays, Playback: &fakePlayback{sessions: map[string]*core.PlaySession{}, limit: 2}, Progress: &fakeProgress{}, ActiveViewer: active, CanPlay: func(*core.Viewer, bool, time.Time) bool { return true }, BitrateLimit: func(*core.Viewer) int { return 0 }, OnTimeline: func(*core.Viewer, core.RatingKey, time.Duration, time.Duration, string) {}, Lookup: func(_ context.Context, _ *core.Viewer, _ core.Device, k core.RatingKey) (*core.Title, error) {
		return &core.Title{Key: k}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close(context.Background()) })

	device := core.Device{ID: "tv"}
	client := clientKey("jellyfin", device)
	record := func(kind, id, alias string, binding any, deadline int64) {
		t.Helper()
		raw, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO clusterplayback_plays (kind,session,alias,viewer,device,node,boot,epoch,version,expires,binding,deadline) VALUES (?,?,?,2,?,'old','old-boot',1,1,?,?,?)`, kind, id, alias, map[string]string{"live": client, "jellyfin": device.ID}[kind], later, string(raw), deadline)
	}
	public := func(id string) frontend.Session {
		return frontend.Session{ID: id, ViewerID: 2, Protocol: "jellyfin", Device: device}
	}
	live := func(id string) any {
		p := public(id)
		p.Channel = "channel"
		return map[string]any{"Broker": liveBrokerBinding{Public: p, Grant: "grant", ClientID: client}}
	}
	film := filmBinding{neutralBinding: neutralBinding{Version: 1, Public: public("film"), ClientID: client, PlayID: "source", Grant: "grant"}}
	film.Public.Item = core.MovieKey(1)
	film.Binding.ID, film.Binding.PlayID, film.Binding.Key = "film", "source", film.Public.Item

	ask := func(id, grant string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		b.ServeMediaFor("jellyfin", w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/media/"+id+"/"+grant+"/live/index.m3u8", nil))
		if w.Code != want {
			t.Errorf("%s with %s: %d %.120s, want %d", id, grant, w.Code, w.Body.String(), want)
		}
		if want == http.StatusServiceUnavailable && w.Header().Get("Retry-After") == "" {
			t.Errorf("%s: no word on when to ask again", id)
		}
	}

	// Another server's lease still runs.
	record("live", "tune-held", "held", live("held"), later)
	record("jellyfin", "film", "", film, later)
	for _, id := range []string{"held", "film"} {
		ask(id, "guessed", http.StatusNotFound)
		ask(id, "grant", http.StatusServiceUnavailable)
	}
	ask("nobody", "grant", http.StatusNotFound)

	// The old server's last write lands while this one waits for its lease.
	record("live", "tune-moved", "moved", live("moved"), time.Now().Add(100*time.Millisecond).UnixMilli())
	meanwhile = func() { exec(`UPDATE clusterplayback_plays SET version=version+1 WHERE session='tune-moved'`) }
	ask("moved", "grant", http.StatusOK)
}
