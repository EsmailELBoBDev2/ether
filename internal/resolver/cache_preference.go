package resolver

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
)

type cacheAutoKey struct{}

func (s *Service) SetLocalCacheStates(fn func(context.Context, []string) map[string]core.ReleaseCacheState) {
	s.cfgMu.Lock()
	s.localCacheStates = fn
	s.cfgMu.Unlock()
}

// preferCachedUsenetPeers ranks cached copies after the profile and device
// gates. Only eligible Usenet slots are reordered, preserving the positions
// reserved for local files, other sources and explicitly preferred editions.
func (s *Service) preferCachedUsenetPeers(ctx context.Context, req core.ResolveRequest, cands []candidate) {
	if ctx.Value(cacheAutoKey{}) == nil || !core.IsAutoVersionSelector(req.Prefer) || len(cands) == 0 {
		return
	}
	for i := range cands {
		cands[i].cacheTier = 0
	}
	lead := cands[0]
	if !cacheUsenetEligible(lead) {
		return
	}
	tallest := lead.keys.height
	for _, c := range cands {
		if cacheProfileEligible(c) && c.keys.height > tallest {
			tallest = c.keys.height
		}
	}
	var slots []int
	var copies []candidate
	var ids []string
	seen := make(map[string]bool)
	for i, c := range cands {
		if !cacheUsenetPeer(lead, c) {
			continue
		}
		slots = append(slots, i)
		copies = append(copies, c)
		if c.keys.height == tallest && !seen[c.rel.ID] {
			ids = append(ids, c.rel.ID)
			seen[c.rel.ID] = true
		}
	}
	if len(slots) < 2 || len(ids) == 0 {
		return
	}
	s.cfgMu.RLock()
	load := s.localCacheStates
	s.cfgMu.RUnlock()
	if load == nil {
		return
	}
	slices.Sort(ids)
	key, _ := json.Marshal(ids)
	states, _ := reqmemo.Do(ctx, "resolver:disk-cache:"+string(key), func() (map[string]core.ReleaseCacheState, error) {
		return load(ctx, ids), ctx.Err()
	})
	newest, tied := -1, false
	var lastPlayed time.Time
	for i := range copies {
		if copies[i].keys.height != tallest {
			continue
		}
		state := states[copies[i].rel.ID]
		switch {
		case core.CacheComplete(state.Bytes, state.Size):
			copies[i].cacheTier = 2
		case state.Bytes <= 0 || state.LastPlayed.IsZero():
		case state.LastPlayed.After(lastPlayed):
			newest, lastPlayed, tied = i, state.LastPlayed, false
		case state.LastPlayed.Equal(lastPlayed) && copies[i].rel.ID != copies[newest].rel.ID:
			tied = true
		}
	}
	if newest >= 0 && !tied {
		for i := range copies {
			if copies[i].rel.ID == copies[newest].rel.ID {
				copies[i].cacheTier = 1
			}
		}
	}
	slices.SortStableFunc(copies, func(a, b candidate) int { return b.cacheTier - a.cacheTier })
	for i, slot := range slots {
		cands[slot] = copies[i]
	}
}

func cacheUsenetEligible(c candidate) bool {
	return cacheProfileEligible(c) && c.rel.ID != "" && c.rel.Protocol == core.ProtocolUsenet &&
		!c.keys.pack && !c.rel.UsenetEpisodePack() && !c.rel.OpensOnDemand() && !c.localFirst &&
		c.keys.addonOrder == 0
}

func cacheProfileEligible(c candidate) bool {
	return !c.identityWeak && !c.identityConflict && !c.audioUnverified && c.langOK &&
		!c.belowScore && !c.fallback && c.policy.Fallback == 0
}

func cacheUsenetPeer(lead, c candidate) bool {
	return cacheUsenetEligible(lead) && cacheUsenetEligible(c) &&
		lead.audioEvidence == c.audioEvidence &&
		(lead.trackPreference > 0) == (c.trackPreference > 0) &&
		lead.rel.Info.Edition == c.rel.Info.Edition && lead.preferredStereo == c.preferredStereo &&
		lead.videoPenalty == c.videoPenalty && lead.keys.sourceBand == c.keys.sourceBand &&
		lead.hasViewerSubtitles == c.hasViewerSubtitles && lead.sourcePreferred == c.sourcePreferred
}

// cachedUsenetPrecedes protects the cache tie-break during ready-source reuse
// without changing the existing races between different kinds of source.
func cachedUsenetPrecedes(lead, backup candidate) bool {
	return lead.cacheTier > backup.cacheTier && cacheUsenetPeer(lead, backup)
}
