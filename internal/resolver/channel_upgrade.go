package resolver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releasepolicy"
)

// ChannelUpgradeCandidate ranks a separate slate using the owner's profile.
// Downloads and ambiguous remote paths cannot enter this slate. Native files
// are scoped to the viewer and have no provider connection to reserve.
func (s *Service) ChannelUpgradeCandidate(ctx context.Context, req core.ResolveRequest, up core.ChannelSourceUpgrade) (core.Release, bool) {
	if req.Title == nil || req.Client.BroadcastBitrateKbps <= 0 || !up.Allowed() {
		return core.Release{}, false
	}
	if _, pinned := s.PinFor(req.Title.Key); pinned {
		return core.Release{}, false
	}
	if s.viewerTitleChoiceForResolve(ctx, req, nil) != nil {
		return core.Release{}, false
	}
	req.Exclude = append(slices.Clone(req.Exclude), req.Client.BroadcastExclude...)
	ctx = core.WithLocalResponse(ctx)
	results := s.nativeLocalFilesFor(ctx, req)
	baselineID := req.Client.BroadcastReadyRelease
	if baselineID != "" {
		if r, ok := s.LookupRelease(baselineID); ok && !isNativeLocalFile(r) {
			results = withRelease(results, r)
		}
	}
	results = slices.DeleteFunc(results, func(r core.Release) bool {
		if r.ID == baselineID {
			return false
		}
		return r.ID == "" || !isNativeLocalFile(r) || !r.GrantedLocalFile() || r.Size <= 0 ||
			strings.HasSuffix(strings.ToLower(r.Name), ".strm") || r.Info.FullSeason ||
			s.channelTrialStalled(r) || !releasepolicy.ChannelUpgradeListingAllowed(r, up)
	})
	if len(results) == 0 {
		return core.Release{}, false
	}
	ordinary := req.Client
	req.Client.MaxBitrateKbps = ordinary.QualityRuleMaxBitrateKbps
	req.Client.MaxHeight = releasepolicy.ChannelUpgradeHeight(up)
	req.Client.HDR10, req.Client.DolbyVision = up.HDR, up.HDR
	decision := decideProfile(s.qualityCfg(), req.Client, req.User, titleTarget(req.Title, s.membershipFor(ctx, req.Title)))
	req.Client = decision.caps
	ranked, _, err := s.rankCandidatesWith(ctx, req, s.cachedSearchRequest(req.Title), decision.profile, results, nil, "", rankEnv{channelTrial: true})
	if err != nil || len(ranked) == 0 {
		return core.Release{}, false
	}
	best := ranked[0]
	if best.rel.ID == baselineID || !best.localFirst || best.identityWeak || best.identityConflict ||
		best.belowScore || best.fallback || !best.langOK || best.audioKnownWrong ||
		releasepolicy.ChannelSourceAllowed(best.rel, req.Title.Runtime, ordinary.BroadcastBitrateKbps) {
		return core.Release{}, false
	}
	return best.rel, true
}

func (s *Service) ObserveChannelUpgradeStall(r core.Release) {
	now := s.now()
	s.delivery.mu.Lock()
	defer s.delivery.mu.Unlock()
	if s.delivery.channelTrialStalls == nil {
		s.delivery.channelTrialStalls = make(map[string]time.Time)
	}
	if len(s.delivery.channelTrialStalls) >= 256 {
		for key, at := range s.delivery.channelTrialStalls {
			if now.Sub(at) >= 2*time.Minute {
				delete(s.delivery.channelTrialStalls, key)
			}
		}
	}
	if len(s.delivery.channelTrialStalls) < 256 {
		s.delivery.channelTrialStalls[r.ID] = now
	}
}

func (s *Service) channelTrialStalled(r core.Release) bool {
	s.delivery.mu.Lock()
	at, exists := s.delivery.channelTrialStalls[r.ID]
	s.delivery.mu.Unlock()
	return exists && s.now().Sub(at) < 2*time.Minute
}
