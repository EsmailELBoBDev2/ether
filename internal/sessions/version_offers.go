package sessions

import (
	"context"
	"errors"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/lru"
)

type versionOfferScope struct {
	protocol frontend.Protocol
	viewer   int64
	device   string
	handle   string
}

func (v *versionHandles) RememberVersionOffer(scope frontend.VersionScope, handle string, variant core.ReleaseVariant) {
	if scope.Viewer == nil || scope.Device.ID == "" || scope.Protocol != v.protocol || handle == "" {
		return
	}
	if core.IsExplicitVersionSlotSelector(variant.ID) && (variant.Release.ID == "" || variant.Release.ID == variant.ID) {
		// Cold menu slots carry no concrete release.
		variant.Release = core.Release{}
	} else if core.IsAutoVersionSelector(variant.Release.ID) || core.IsExplicitVersionSlotSelector(variant.Release.ID) {
		return
	}
	key := versionOfferScope{scope.Protocol, scope.Viewer.ID, scope.Device.ID, normalizeVersionHandle(handle)}
	// Only stream facts participate in track selection. Do not retain heavy
	// probe data such as keyframe tables for every rendered menu.
	variant.Info = core.MediaInfo{Streams: slices.Clone(variant.Info.Streams), Estimated: variant.Info.Estimated}
	b := v.broker
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.versionOffersShown == nil {
		b.versionOffersShown = lru.New(lru.Options[versionOfferScope, core.ReleaseVariant]{MaxEntries: 4096})
	}
	b.versionOffersShown.Add(key, variant)
}

func (b *Broker) shownVersionOffer(protocol frontend.Protocol, viewer int64, device, handle string) core.ReleaseVariant {
	b.mu.Lock()
	defer b.mu.Unlock()
	if handle == "" || b.versionOffersShown == nil {
		return core.ReleaseVariant{}
	}
	offer, _ := b.versionOffersShown.Get(versionOfferScope{protocol, viewer, device, handle})
	return offer
}

func remapOfferedAudio(intent *frontend.PlayIntent, offered, opened core.MediaInfo) {
	if !intent.AudioSet && intent.AudioOrdinal == nil {
		return
	}
	index := intent.Options.AudioStream
	if !intent.AudioSet {
		index, _ = sourceTrackIndex(offered, "audio", *intent.AudioOrdinal)
	}
	intent.AudioOrdinal = nil
	intent.AudioSet, intent.Options.AudioStream = false, -1
	for pos, stream := range offered.Streams {
		if stream.Type != "audio" || stream.Index != index || stream.Language == "" {
			continue
		}
		if match := frontend.ResolveAudio(&stream, pos, opened); match >= 0 {
			intent.AudioSet, intent.Options.AudioStream = true, opened.Streams[match].Index
		}
		return
	}
}

// prepareListedVersion opens the recorded release through normal source
// admission, then tries the configured slot and finally Auto if it is gone.
func (b *Broker) prepareListedVersion(ctx context.Context, playback core.SurfaceScopedPlayback, v *core.Viewer, req frontend.PlanRequest, selector, release string, exact bool, offer core.ReleaseVariant) (*core.PlaySession, error) {
	open := func(ctx context.Context, release string, exact bool) (*core.PlaySession, error) {
		return b.prepareSurface(ctx, playback, v, req.Item, req.Caps, release, exact)
	}
	canFallback := func(err error) bool {
		return ctx.Err() == nil && errors.Is(exactVersionOpenError(err), core.ErrVersionUnavailable)
	}
	logFallback := func(next string) {
		if b.deps.Logger != nil {
			b.deps.Logger.Info("listed version no longer playable", "item", req.Item, "protocol", req.Protocol,
				"fallback", next, "reason", core.ErrVersionUnavailable)
		}
	}
	slot := offer.ID
	if core.IsExplicitVersionSlotSelector(selector) {
		slot = selector
	}
	if exact {
		candidate := offer.Release
		if b.deps.LookupVersionRelease != nil {
			// An active-release row may only carry display facts.
			if current, ok := b.deps.LookupVersionRelease(req.Item, release); ok {
				candidate = current
			}
		}
		exactCtx := ctx
		if candidate.ID == release && (candidate.Protocol != "" || candidate.NZBURL != "" || candidate.NZBRef != "" || candidate.GUID != "") {
			exactCtx = core.WithExactReleaseChoice(ctx, candidate)
		}
		ps, err := open(exactCtx, release, true)
		if !canFallback(err) {
			return ps, err
		}
		if !core.IsExplicitVersionSlotSelector(slot) {
			logFallback("auto")
			return open(ctx, "", false)
		}
		logFallback("same slot")
	}
	ps, err := open(ctx, slot, false)
	if !canFallback(err) {
		if err == nil && ps != nil && !ps.Resolution.MatchesVersion(slot) {
			logFallback("auto")
		}
		return ps, err
	}
	logFallback("auto")
	return open(ctx, "", false)
}
