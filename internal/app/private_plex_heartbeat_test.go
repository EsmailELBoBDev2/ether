package app

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/sessions"
	"github.com/braedonsaunders/ether/internal/store"
)

type heartbeatRuntime struct {
	privatePlayback
	*operabilityTranscoder
	playID  string
	checked chan struct{}
}

func (r *heartbeatRuntime) Supports(core.HLSRequest) bool { return true }
func (r *heartbeatRuntime) Allocated(id string) bool {
	_, ok := r.Session(id)
	return ok
}
func (r *heartbeatRuntime) OwnsPublicSession(id string) bool { return r.Allocated(id) }
func (r *heartbeatRuntime) StartDistributedHLS(ctx context.Context, _ int64, playID, _ string, q core.HLSRequest) (core.HLSSession, error) {
	r.mu.Lock()
	r.playID = playID
	r.mu.Unlock()
	return r.StartHLS(ctx, q)
}
func (r *heartbeatRuntime) OwnsPlexExecution(id, playID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	owned := r.live[id] != nil && r.playID == playID
	if owned {
		select {
		case r.checked <- struct{}{}:
		default:
		}
	}
	return owned
}

type heartbeatPlayback struct {
	*activityPlayback
	stopped chan struct{}
}

func (p *heartbeatPlayback) Stop(id string) {
	p.activityPlayback.Stop(id)
	select {
	case p.stopped <- struct{}{}:
	default:
	}
}

// As in TestPlexBrokerAdoptsSameReleaseAcrossNodes, the decision moves
// between brokers. Here the first one is already feeding a conversion.
func TestPlexBrokerAdoptsSameReleaseAcrossNodesAutomatic(t *testing.T) {
	ctx := context.Background()
	db, hub := store.OpenTest(t), clusterbus.NewHub()
	viewer, device := &core.Viewer{ID: 7}, core.Device{ID: "living-room"}
	item := core.MovieKey(42)
	caps := core.ClientCaps{ClientID: device.ID, Protocol: "plex"}
	const id = "client-encoder-id"
	active := func(context.Context, int64) (*core.Viewer, error) { return viewer, nil }
	open := func(node string) (*sessions.Broker, *heartbeatPlayback, *heartbeatRuntime) {
		t.Helper()
		bus := hub.Node(node)
		events := sessions.NewEventBus(bus, active)
		t.Cleanup(events.Close)
		rt := &heartbeatRuntime{operabilityTranscoder: &operabilityTranscoder{max: 1}, checked: make(chan struct{}, 1)}
		info, _ := rt.Probe(ctx, "")
		source := &core.PlaySession{
			ID: node, UserID: viewer.ID, ClientID: device.ID, Client: caps, Key: item, Info: *info, StartedAt: time.Now(),
			Source:     &operabilitySource{id: "shared-release", body: []byte("movie")},
			Resolution: &core.Resolution{Title: item, Release: core.Release{ID: "shared-release"}, HealthVerified: true},
		}
		p := &heartbeatPlayback{&activityPlayback{entries: map[string]*core.PlaySession{node: source}}, make(chan struct{}, 1)}
		b, err := sessions.NewBroker(sessions.BrokerDeps{
			SurfacePolicy: sessionPolicy, DB: db, Cluster: bus, Events: events, ActiveViewer: active,
			Playback: p, Transcoder: &operabilityTranscoder{}, Progress: activityProgress{},
			DistributedHLS: &autoDistributedHLS{p: &deploymentRuntime{playback: rt, autoManaged: true}},
			CanPlay:        func(*core.Viewer, bool, time.Time) bool { return true },
			BitrateLimit:   func(*core.Viewer) int { return 0 },
			OnTimeline:     func(*core.Viewer, core.RatingKey, time.Duration, time.Duration, string) {},
			Lookup: func(context.Context, *core.Viewer, core.Device, core.RatingKey) (*core.Title, error) {
				return &core.Title{Key: item, Type: core.TypeMovie}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.Close(ctx) })
		admit := sessions.WithPlanAdmission(ctx, func(context.Context) (sessions.PlanAdmission, error) {
			return sessions.PlanAdmission{Source: source, Protocol: core.ProtocolHLS}, nil
		})
		plan, err := b.Plan(admit, frontend.PlanRequest{
			Viewer: viewer, Device: device, Protocol: "plex", Item: item, Caps: caps,
			Intent: frontend.PlayIntent{ClientSessionID: id, PlaybackID: "player"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Open(admit, frontend.OpenRequest{Viewer: viewer, Device: device, Protocol: "plex", PlanID: plan.ID}); err != nil {
			t.Fatal(err)
		}
		return b, p, rt
	}
	a, p, rt := open("first")
	hls, err := a.StartSegmentedHLS(ctx, viewer, "first", id, core.HLSRequest{SessionID: id, ReleaseID: "shared-release"})
	if err != nil {
		t.Fatal(err)
	}
	b, _, peer := open("second")
	var owner string
	if err := db.QueryRowContext(ctx, "SELECT node_id FROM plex_sessions WHERE id=? AND active=1", id).Scan(&owner); err != nil || owner != "second" {
		t.Fatalf("decision owner = %q, want second (%v)", owner, err)
	}
	kick := func() {
		if err := hub.Node("second").Publish(ctx, "sessions:ownership-changed", nil); err != nil {
			t.Fatal(err)
		}
	}
	// The first signal may already be queued. The next two guarantee
	// a complete heartbeat after the second broker published its row.
	for range 3 {
		kick()
		select {
		case <-p.stopped:
			t.Fatal("first broker stopped the source feeding its live conversion")
		case <-rt.checked:
		case <-t.Context().Done():
			t.Fatal("heartbeat did not check the execution")
		}
	}
	if got, ok := a.SegmentedHLSSession(id); !ok || got != hls || rt.starts()+peer.starts() != 1 {
		t.Fatal("expected the original conversion and no other start")
	}
	rt.Stop(id)
	kick()
	select {
	case <-p.stopped:
	case <-t.Context().Done():
		t.Fatal("first broker kept its source after execution ended")
	}
	if got, ok := b.PlexSessionSource(id); !ok || got != "second" {
		t.Fatal("retirement lost the second broker's decision")
	}
}
