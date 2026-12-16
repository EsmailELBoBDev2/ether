package sessions

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/transcode"
)

type velaDeliveryKey struct {
	viewer                   int64
	device, address, network string
}

type velaDeliveryLimit struct {
	kbps int
	at   time.Time
}

const velaDeliveryLifetime = 90 * time.Second

func (b *Broker) velaOpeningPolicy(s *brokerSession, ps *core.PlaySession, hint *frontend.VelaABRHint) *core.VelaOpeningPolicy {
	key := velaDeliveryKey{s.public.ViewerID, s.clientID, s.caps.ClientIP, hint.NetworkClass}
	policy := &core.VelaOpeningPolicy{EpisodeOffset: ps.SegmentStart}
	now := b.deps.Now()
	if !s.caps.NoPlaybackTelemetry && key.device != "" && key.address != "" {
		b.mu.Lock()
		last := b.velaDelivery[key]
		b.mu.Unlock()
		if now.Sub(last.at) < velaDeliveryLifetime {
			policy.RouteKbps = last.kbps
		}
		policy.ObserveDelivery = func(kbps int) { b.noteVelaDelivery(key, kbps) }
	}
	policy.SustainableKbps = hint.SustainableBitrateKbps
	clientHistory := hint.EstimateSource == "history" && hint.SustainableBitrateKbps > 0
	policy.Uncertain = !clientHistory || policy.RouteKbps <= 0
	if !clientHistory && policy.RouteKbps <= 0 {
		policy.SeedHeight = 1080
		if hint.NetworkClass == "metered" {
			policy.SeedHeight = 720
		}
	}
	if meter, ok := b.deps.Playback.(interface{ RecentSourceRouteKbps(*core.PlaySession) int }); ok {
		policy.SourceRouteKbps = meter.RecentSourceRouteKbps(ps)
		policy.RouteKbps = stricterLimit(policy.RouteKbps, policy.SourceRouteKbps)
	}
	return policy
}

func (b *Broker) noteVelaDelivery(key velaDeliveryKey, kbps int) {
	now := b.deps.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.velaDelivery == nil {
		b.velaDelivery = make(map[velaDeliveryKey]velaDeliveryLimit)
	}
	last, exists := b.velaDelivery[key]
	if !exists && len(b.velaDelivery) >= 1024 {
		for k, value := range b.velaDelivery {
			if now.Sub(value.at) >= velaDeliveryLifetime {
				delete(b.velaDelivery, k)
			}
		}
		if len(b.velaDelivery) >= 1024 {
			return
		}
	}
	// React to lower capacity immediately. Recover gradually as reads improve.
	if now.Sub(last.at) < velaDeliveryLifetime && kbps > last.kbps {
		kbps = last.kbps + (kbps-last.kbps)/4
	}
	b.velaDelivery[key] = velaDeliveryLimit{kbps, now}
}

func (b *Broker) velaOpeningSet(ps *core.PlaySession, s *brokerSession, request *core.HLSRequest, dec core.Decision, hint *frontend.VelaABRHint, hardCap int) (core.Decision, []core.QualityVariant, []core.QualityLimitation, string) {
	policy := b.velaOpeningPolicy(s, ps, hint)
	request.VelaOpening = policy

	// The viewport limits Auto. Explicit quality and original paths use the
	// original session policy when requested.
	viewport := *s
	viewport.opts.MaxWidth = stricterLimit(s.opts.MaxWidth, hint.Viewport.Width)
	viewport.opts.MaxHeight = stricterLimit(s.opts.MaxHeight, hint.Viewport.Height)
	w, h := transcode.HLSVideoSize(ps.Info, dec)
	if dec.VideoCopy {
		peak := transcode.VerifiedCopyPeakKbps(ps.Info, request.SegmentDuration)
		if policy.Uncertain || peak <= 0 || !policy.Fits(peak) ||
			(hardCap > 0 && peak > hardCap) || w > viewport.opts.MaxWidth || h > viewport.opts.MaxHeight {
			if encoded, ok := b.budgetedHLSEncode(ps, &viewport, dec, hardCap); ok {
				dec = encoded
			} else {
				return dec, nil, nil, "bitrate_limit"
			}
		}
	}
	w, h = transcode.HLSVideoSize(ps.Info, dec)
	if !dec.VideoCopy && (w > viewport.opts.MaxWidth || h > viewport.opts.MaxHeight) {
		if encoded, ok := b.budgetedHLSEncode(ps, &viewport, dec, hardCap); ok {
			dec = encoded
		}
	}
	policy.MaxWidth, policy.MaxHeight = viewport.opts.MaxWidth, viewport.opts.MaxHeight
	if !dec.VideoCopy {
		dec = b.adaptiveVideoDecision(ps, &viewport, dec)
	}
	return b.adaptiveVariants(ps, &viewport, dec, hardCap)
}
