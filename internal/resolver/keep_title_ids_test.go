package resolver

import (
	"context"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestKeepTitleIDConflictDoesNotSuppressPlay(t *testing.T) {
	for _, elapsed := range []time.Duration{0, time.Hour} {
		t.Run(elapsed.String(), func(t *testing.T) {
			clock := &fakeClock{t: time.Unix(1800000000, 0)}
			keep, play := core.WithKeptBackground(t.Context()), core.WithExplicitPlay(t.Context())
			checked := false
			verify := func(ctx context.Context, _ core.MediaType, _, _ core.IDs) (TitleIDVerdict, error) {
				if core.KeepWork(ctx) {
					checked = true
					return TitleIDConflict, nil
				}
				return TitleIDVerified, nil
			}
			svc := New(&fakeIndexer{}, fakeHealth{}, nil, testCfg(), Options{Now: clock.now, VerifyTitleIDs: verify})
			defer svc.Close()
			ep := iLiveAloneE674Title()
			req := searchRequestFor(ep)
			rel := parsedEpisodeRel("alt", "I.Live.Alone.E674.241115.1080p.WEB-DL-NEXT", 1800)
			rel.TitleIDs = core.IDs{TVDB: 998877}
			svc.prepareTitleIDVerifications(keep, ep, req, "", []core.Release{rel})
			if !checked {
				t.Fatal("missing Keep lookup")
			}
			// Play can verify immediately through a newly configured official
			// source, or after its own alias retry interval.
			clock.add(elapsed)
			svc.prepareTitleIDVerifications(play, ep, req, "", []core.Release{rel})
			if got := svc.applyVerifiedTitleIDs(rel, ep, req); got.TitleIDs != req.IDs {
				t.Fatal("Keep conflict suppressed Play verification", got.TitleIDs)
			}
		})
	}
}
