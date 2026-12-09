package sessions

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/store"
)

type precheckRecordingPlayback struct {
	*fakePlayback
	warmed    int
	prechecks []string
}

func (p *precheckRecordingPlayback) Prewarm(context.Context, *core.User, core.RatingKey, core.ClientCaps, core.PrewarmOptions) bool {
	p.warmed++
	return true
}

func (p *precheckRecordingPlayback) PrecheckVersion(_ context.Context, _ *core.User, _ core.RatingKey, _ core.ClientCaps, selector string, _ core.Release) bool {
	p.prechecks = append(p.prechecks, selector)
	return true
}

// A picked version's item read (Jellyfin Web, right before Play) pre-checks
// that version through the handle the viewer was given, and never makes an
// Auto warm-up. Handles of another item, a mismatched release, Auto handles
// and non-exact versions do nothing; a plain detail read still warms Auto.
func TestWarmDetailVersionHandlePrechecksOnlyThatVersion(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	active := func(_ context.Context, id int64) (*core.Viewer, error) { return &core.Viewer{ID: id}, nil }
	events := NewEventBus(nil, active)
	defer events.Close()
	slot := core.VersionSelectorPrefix + "eyJrIjoidGllciJ9"
	variants := []core.ReleaseVariant{{ID: core.KindAutoVersionID, Auto: true}, {ID: slot, Release: core.Release{ID: "rel-slot"}}}
	pb := &precheckRecordingPlayback{fakePlayback: &fakePlayback{sessions: map[string]*core.PlaySession{}, limit: 4}}
	lookup := func(_ context.Context, _ *core.Viewer, _ core.Device, k core.RatingKey) (*core.Title, error) {
		return &core.Title{Key: k, Type: core.TypeMovie}, nil
	}
	b, err := NewBroker(BrokerDeps{SurfacePolicy: testSessionPolicy, DB: db, Events: events, Playback: pb, Transcoder: fakeBrokerTranscoder{}, Progress: &fakeProgress{}, ActiveViewer: active,
		CanPlay: func(*core.Viewer, bool, time.Time) bool { return true }, BitrateLimit: func(*core.Viewer) int { return 0 },
		OnTimeline: func(*core.Viewer, core.RatingKey, time.Duration, time.Duration, string) {}, Lookup: lookup, MediaLookup: lookup,
		Variants: func(context.Context, *core.Viewer, *core.Title, core.ClientCaps) ([]core.ReleaseVariant, error) {
			return variants, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(ctx)
	vh, err := NewVersionHandles(db, b, "jellyfin", testVersionKey)
	if err != nil {
		t.Fatal(err)
	}
	viewer, dev := &core.Viewer{ID: 1}, core.Device{ID: "web"}
	item := core.MovieKey(3)
	scope := frontend.VersionScope{Viewer: viewer, Device: dev, Protocol: "jellyfin"}
	handle, err := vh.Issue(ctx, scope, item, slot)
	if err != nil {
		t.Fatal(err)
	}
	other, err := vh.Issue(ctx, scope, core.MovieKey(4), slot)
	if err != nil {
		t.Fatal(err)
	}
	base := frontend.PlanRequest{Viewer: viewer, Device: dev, Protocol: "jellyfin", Item: item, Caps: core.ClientCaps{Product: "Jellyfin Web", ClientID: "web"},
		Intent: frontend.PlayIntent{ReadTracks: true}}

	picked := base
	picked.Version, picked.ResolvedRelease, picked.Intent.ExactVersion = handle, slot, true
	if !b.WarmDetail(ctx, picked) || len(pb.prechecks) != 1 || pb.prechecks[0] != slot || pb.warmed != 0 {
		t.Fatalf("picked version: prechecks=%v warmed=%d", pb.prechecks, pb.warmed)
	}

	for name, req := range map[string]frontend.PlanRequest{
		"not exact":  func() frontend.PlanRequest { r := picked; r.Intent.ExactVersion = false; return r }(),
		"auto pick":  func() frontend.PlanRequest { r := picked; r.Intent.AutoVersion = true; return r }(),
		"other item": func() frontend.PlanRequest { r := picked; r.Version = other; return r }(),
		"stale release": func() frontend.PlanRequest {
			r := picked
			r.ResolvedRelease = "rel-other"
			return r
		}(),
	} {
		if b.WarmDetail(ctx, req) {
			t.Fatalf("%s: warmed", name)
		}
	}
	if len(pb.prechecks) != 1 || pb.warmed != 0 {
		t.Fatalf("refused requests did work: prechecks=%v warmed=%d", pb.prechecks, pb.warmed)
	}

	if !b.WarmDetail(ctx, base) || pb.warmed != 1 || len(pb.prechecks) != 1 {
		t.Fatalf("plain detail: prechecks=%v warmed=%d", pb.prechecks, pb.warmed)
	}
}
