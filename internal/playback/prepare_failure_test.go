package playback

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

type failedPlayResolver struct {
	core.Resolver
	pool  string
	tries int
}

func (r *failedPlayResolver) CandidateRevision(*core.Title) (string, bool) { return r.pool, true }
func (r *failedPlayResolver) Resolve(context.Context, core.ResolveRequest) (*core.Resolution, error) {
	r.tries++
	return nil, core.ErrNoCopyFound
}

func TestFailedPlaySelectionChanges(t *testing.T) {
	h := newHarness(t, nil, nil)
	r := &failedPlayResolver{Resolver: h.resolver, pool: "first"}
	h.m.deps.Resolver = r
	caps := defaultCaps("one")
	caps.Protocol = "plex"
	try := func(user *core.User, title core.RatingKey, pick string, want int) {
		t.Helper()
		for range 2 {
			_, err := h.m.PrepareWithin(t.Context(), 0, user, title, caps, pick, pick != "")
			if err == nil || r.tries != want {
				t.Fatalf("pick=%q: %v, %d resolves, want %d", pick, err, r.tries, want)
			}
		}
	}
	try(owner, movieKey, "", 1)
	try(friend, movieKey, "", 2)
	try(owner, movie2, "", 3)
	try(owner, movieKey, "a", 4)
	try(owner, movieKey, "b", 5)
	caps.ClientID = "two"
	try(owner, movieKey, "", 6)
	caps.MaxBitrateKbps = 2500
	try(owner, movieKey, "", 7)
	h.m.SetConfig(h.cfg)
	try(owner, movieKey, "", 8)
	r.pool = "another release"
	try(owner, movieKey, "", 9)
	h.m.InvalidateTitle(movieKey)
	try(owner, movieKey, "", 10)
}

func TestRememberOnlyFinalPrepareFailures(t *testing.T) {
	for _, err := range []error{core.ErrNotAvailable, core.ErrNoCopyFound, core.ErrCopyGone, core.ErrReleaseRejected,
		core.ErrArchiveUnstreamable, core.ErrVideoTranscodingDisabled} {
		if !finalPrepareFailure(err) {
			t.Errorf("forgot %v", err)
		}
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, core.ErrJobsBusy, core.ErrPrepareSlow, core.ErrPreparing,
		core.ErrEncoderPending, core.ErrStreamLimit, core.ErrIndexerHostBusy, core.ErrDownloadQueued, core.ErrDownloadLimit,
		core.ErrBudgetExhausted, core.ErrSourceUnavailable, core.ErrLocalRootOffline, core.ErrDebridAuth, core.ErrPlaybackSourceTimeout} {
		if finalPrepareFailure(errors.Join(core.ErrNotAvailable, err)) {
			t.Errorf("remembered %v", err)
		}
	}
}
