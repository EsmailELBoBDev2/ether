package playback

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const unverifiedLeadOpenBudget = 8 * time.Second

func orderInitialAlternates(s *session, alternates []core.Release, videoCopy map[string]bool, verified map[string][]byte, auto bool) []core.Release {
	order := func(a, b core.Release) int { return initialAlternateOrder(s, videoCopy, a, b) }
	if videoCopy == nil {
		alternates = s.orderFallbackQuality(alternates)
	} else if !slices.IsSortedFunc(alternates, order) {
		alternates = slices.Clone(alternates)
		slices.SortStableFunc(alternates, order)
	}
	if len(verified) > 0 && auto {
		alternates = slices.Clone(alternates)
		slices.SortStableFunc(alternates, func(a, b core.Release) int {
			switch {
			case videoCopy[a.ID] != videoCopy[b.ID]:
				return order(a, b)
			case len(verified[a.ID]) > 0 && len(verified[b.ID]) == 0:
				return -1
			case len(verified[a.ID]) == 0 && len(verified[b.ID]) > 0:
				return 1
			default:
				return 0
			}
		})
	}
	return alternates
}

func (m *Manager) unverifiedLeadContext(ctx context.Context, s *session, res *core.Resolution, tried []string, audioRejected []core.Release, videoCopy map[string]bool, verified map[string][]byte, checkedOnly bool) (context.Context, context.CancelFunc) {
	if m.deps.FetchNZB == nil || len(res.Alternates) == 0 || core.PlaybackAudioSearch(ctx).Exhausted() {
		return ctx, func() {}
	}
	exclude := append(slices.Clone(tried), res.Release.ID)
	m.mu.Lock()
	exclude = append(exclude, m.staleReleasesLocked(s.ident.key, m.now())...)
	m.mu.Unlock()
	gate := m.failoverPreferenceGate(ctx, s, exclude)
	cfg := m.config().Resolver
	usenetFirst := strings.EqualFold(strings.TrimSpace(cfg.SourcePreference), "usenet") && (cfg.SourceAlwaysFirst || !checkedOnly)
	ordered := orderInitialAlternates(s, res.Alternates, videoCopy, verified, true)
	if s.caps.Protocol == "plex" {
		ordered = m.plexAudioAlternates(ctx, core.PlaybackAudioSearch(ctx), ordered)
	}
	first := true
	for _, alt := range ordered {
		payload := verified[alt.ID]
		if checkedOnly && len(payload) == 0 || usenetFirst && alt.Protocol != core.ProtocolUsenet {
			continue
		}
		if alt.ID == "" || slices.Contains(exclude, alt.ID) || slices.Contains(s.caps.BroadcastExclude, alt.ID) ||
			gate.blocks(alt.ID) || !m.ownerPinAllows(s, alt.ID) || m.alternateUnreachable(alt) ||
			!m.channelSourceAllowed(s, alt) || m.titleReleaseRejected(ctx, s.ident.key, alt) ||
			m.releaseNamesakeRejected(ctx, s, alt) || audioExcluded(audioRejected, alt) || !m.releaseMatchesTitle(ctx, alt, s.title) {
			continue
		}
		if sameStartupTier(s, res.Release, alt, videoCopy) {
			budget := unverifiedLeadOpenBudget
			if deadline, ok := ctx.Deadline(); ok {
				// Leave at least half of the remaining selection time for
				// sequential fallback when resolution used most of it.
				budget = min(budget, time.Until(deadline)/2)
			}
			bounded, cancel := context.WithTimeout(ctx, budget)
			// A previously verified warm-up can end the wait for the lead
			// only if normal sequential failover would choose it next.
			if first && len(payload) > 0 {
				if warm := earlyWarmsFrom(ctx).lookup(alt.ID); warm != nil && warm.payloadHash == sha256.Sum256(payload) {
					select {
					case <-warm.done:
						if warm.ok {
							cancel()
						}
					default:
						done := make(chan struct{})
						go func() {
							defer close(done)
							select {
							case <-warm.done:
								if warm.ok {
									cancel()
								}
							case <-bounded.Done():
							}
						}()
						return bounded, func() { cancel(); <-done }
					}
				}
			}
			return bounded, cancel
		}
		first = false
	}
	return ctx, func() {}
}

func sameStartupTier(s *session, lead, alt core.Release, videoCopy map[string]bool) bool {
	if alt.Protocol != lead.Protocol || alt.GrantedLocalFile() || alt.OpensOnDemand() ||
		s.compareFallbackQuality(lead, alt) != 0 || lead.Score != alt.Score {
		return false
	}
	if videoCopy != nil {
		leadCopy, leadRanked := videoCopy[lead.ID]
		altCopy, altRanked := videoCopy[alt.ID]
		if !leadRanked || !altRanked || leadCopy != altCopy {
			return false
		}
	}
	a, b := lead.Info, alt.Info
	return a.Height == b.Height && a.Source == b.Source && a.Edition == b.Edition &&
		a.HDR10 == b.HDR10 && a.DolbyVision == b.DolbyVision && a.Stereo3D == b.Stereo3D &&
		a.VideoCodec == b.VideoCodec && a.AudioCodec == b.AudioCodec && a.Atmos == b.Atmos && a.Channels == b.Channels
}
