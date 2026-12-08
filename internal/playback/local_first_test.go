package playback

import (
	"context"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

type localPresenceResolver struct {
	*fakeResolver
	mayHaveLocal bool
	preferredID  string
	strictPinID  string
	rechecks     int
}

func (r *localPresenceResolver) MayHaveLocalFile(context.Context, core.ResolveRequest) bool {
	return r.mayHaveLocal
}

func (r *localPresenceResolver) PinnedReleaseID(core.ResolveRequest) string {
	return r.strictPinID
}

func (r *localPresenceResolver) PreferredRelease(core.ResolveRequest) (string, bool) {
	if r.preferredID == "" {
		return "", false
	}
	return r.preferredID, true
}

func (r *localPresenceResolver) RecheckPreparedAuto(_ context.Context, _ core.ResolveRequest, primary *core.Resolution) (*core.Resolution, error) {
	r.rechecks++
	return primary, nil
}

func TestAutomaticSourceMatchesPinRespectsLocalPresence(t *testing.T) {
	rel := mkv("remote", 4<<30, 0)
	h := newHarness(t, []*fakeRelease{rel}, []string{rel.ID})
	res := &localPresenceResolver{fakeResolver: h.resolver}
	h.m.deps.Resolver = res
	title := &core.Title{Key: movieKey, Type: core.TypeMovie, Title: "The Signal"}
	caps := defaultCaps("client")

	if !h.m.AutomaticSourceMatchesPin(t.Context(), title, owner, caps, rel.ID) {
		t.Fatal("title without local or Arr files should keep its echoed Auto release")
	}

	res.mayHaveLocal = true
	if h.m.AutomaticSourceMatchesPin(t.Context(), title, owner, caps, rel.ID) {
		t.Fatal("title with potential local files should re-check Auto instead of pinning echoed remote release")
	}

	discCtx := core.WithDiscNavigation(t.Context())
	if !h.m.AutomaticSourceMatchesPin(discCtx, title, owner, caps, rel.ID) {
		t.Fatal("disc navigation must not force local-file re-selection")
	}
}
