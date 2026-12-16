package resolver

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// RankVelaReplay applies ordinary Auto ranking to the previous Play's
// checked sources. Local response mode keeps metadata and discovery off
// the request path. Hosted ranking uses the full resolver path.
func (s *Service) RankVelaReplay(ctx context.Context, req core.ResolveRequest, profile core.QualityProfile, pool []core.Release) ([]core.Release, error) {
	if usesPluginRanking(profile) {
		return nil, core.ErrNotAvailable
	}
	ctx = core.WithLocalResponse(ctx)
	if req.User != nil {
		ctx = core.WithCatalogViewer(ctx, req.User)
	}
	req = s.withClientDeliveryBudget(req)
	trace := &Trace{}
	cands, _, err := s.rankCandidatesLocal(ctx, req, s.cachedSearchRequest(req.Title), profile, pool, trace, "", false)
	if err != nil {
		return nil, err
	}
	favorRequestedSource(cands, req.Client)
	cands = s.demoteBackingOffUsenet(cands, trace)
	prioritizeOwnerTracksAt(cands, declaredHeight(req.Client))
	s.preferReadyVelaVideoCopy(ctx, req, cands, trace)
	out := make([]core.Release, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.rel)
	}
	return out, nil
}
