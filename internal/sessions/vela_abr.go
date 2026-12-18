package sessions

import (
	"context"
	"net/netip"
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

func (b *Broker) velaOpeningPolicy(s *brokerSession, ps *core.PlaySession, hint *frontend.VelaABRHint, localSource bool) *core.VelaOpeningPolicy {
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
	policy.Uncertain = !clientHistory && policy.RouteKbps <= 0
	if policy.Uncertain {
		policy.SeedHeight = 1080
		if hint.NetworkClass == "metered" {
			policy.SeedHeight = 720
		}
	}
	if meter, ok := b.deps.Playback.(interface{ RecentSourceRouteKbps(*core.PlaySession) int }); ok && !localSource {
		policy.SourceRouteKbps = meter.RecentSourceRouteKbps(ps)
	}
	return policy
}

func (b *Broker) velaOpeningSourceLocal(ctx context.Context, ps *core.PlaySession) bool {
	if source, ok := b.deps.Playback.(interface {
		VelaOpeningSourceLocal(context.Context, *core.PlaySession) bool
	}); ok {
		return source.VelaOpeningSourceLocal(ctx, ps)
	}
	_, local := ps.Source.(core.LocalFileSource)
	return local || ps.Resolution != nil && ps.Resolution.CacheTier == 2
}

// VelaDirectOpeningFits checks whether the original file can open directly.
func (b *Broker) VelaDirectOpeningFits(ctx context.Context, access frontend.SessionAccess, id string, hint *frontend.VelaABRHint) (bool, frontend.VelaOpeningDecision) {
	s, _, err := b.access(ctx, access, id)
	if err != nil {
		return false, frontend.VelaOpeningDecision{}
	}
	ps, ok := b.deps.Playback.Session(s.playID)
	if !ok || ps == nil {
		return false, frontend.VelaOpeningDecision{}
	}
	video := ps.Info.Video()
	if video == nil {
		return false, frontend.VelaOpeningDecision{}
	}
	if hint == nil {
		hint = &frontend.VelaABRHint{NetworkClass: "unmetered"}
	}
	localSource := b.velaOpeningSourceLocal(ctx, ps)
	policy := b.velaOpeningPolicy(s, ps, hint, localSource)
	opening := frontend.VelaOpeningDecision{RouteKbps: policy.RouteKbps, SourceRouteKbps: policy.SourceRouteKbps}
	if ip, err := netip.ParseAddr(s.caps.ClientIP); err == nil && ip.Unmap().IsPrivate() && !s.caps.Remote &&
		localSource && hint.NetworkClass == "unmetered" && hint.EstimateSource == "seed" && policy.Uncertain {
		opening.Reason = core.VelaLANSeedOpening
		return true, opening
	}
	if s.caps.Remote && policy.SeedHeight > 0 && core.ResolutionTier(video.Width, video.Height) == 2160 {
		return false, opening
	}
	// Match the LAN copy policy. With no client hint, use a measured route
	// if available and otherwise keep the client's ordinary transport choice.
	if hint.EstimateSource == "" || !s.caps.Remote && hint.NetworkClass != "metered" {
		if policy.RouteKbps == 0 && policy.SourceRouteKbps == 0 && policy.SustainableKbps == 0 {
			opening.Reason = "no_estimate"
			return true, opening
		}
		policy.Uncertain = false
	}
	rate := transcode.HLSCopyPeakKbps(ps.Info, 0)
	if localSource {
		// A progressive reader can buffer across bitrate swings. The HLS
		// segment peak includes mux overhead and is used for HLS admission.
		rate = transcode.SourceBitrateKbps(ps.Info)
	}
	opening.Reason = "direct_fits"
	return !policy.Uncertain && rate > 0 && policy.Fits(rate), opening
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

func (b *Broker) velaOpeningSet(ctx context.Context, ps *core.PlaySession, s *brokerSession, request *core.HLSRequest, dec core.Decision, hint *frontend.VelaABRHint, hardCap int) (core.Decision, []core.QualityVariant, []core.QualityLimitation, string) {
	policy := b.velaOpeningPolicy(s, ps, hint, b.velaOpeningSourceLocal(ctx, ps))
	request.VelaOpening = policy

	// A viewport influences the opening encode selection. The ladder still
	// includes policy-eligible renditions at the source size.
	policy.MaxWidth, policy.MaxHeight = hint.Viewport.Width, hint.Viewport.Height
	if dec.VideoCopy {
		peak := transcode.VerifiedCopyPeakKbps(ps.Info, request.SegmentDuration)
		if !s.caps.Remote && hint.NetworkClass != "metered" {
			// When the switching clock is unverified, keep the original
			// on a standalone copy timeline with separate fixed choices.
			copyPeak := transcode.HLSCopyPeakKbps(ps.Info, request.SegmentDuration)
			if peak <= 0 && (policy.RouteKbps == 0 && policy.SourceRouteKbps == 0 && policy.SustainableKbps == 0 || copyPeak > 0 && policy.Fits(copyPeak)) &&
				(hardCap == 0 || copyPeak > 0 && copyPeak <= hardCap) {
				return dec, nil, nil, "local_video_copy"
			}
			// A capable LAN client can start with a verified copy clock
			// before it has any delivery history.
			policy.Uncertain, policy.SeedHeight = false, 0
		}
		if policy.Uncertain || peak <= 0 || !policy.Fits(peak) || (hardCap > 0 && peak > hardCap) {
			if encoded, ok := b.budgetedHLSEncode(ps, s, dec, hardCap); ok {
				if peak > 0 && (hardCap == 0 || peak <= hardCap) {
					encoded.ClientOpeningCopyKbps = peak
				}
				dec = encoded
			} else {
				return dec, nil, nil, "bitrate_limit"
			}
		}
	}
	if !dec.VideoCopy {
		copyPeak := dec.ClientOpeningCopyKbps
		dec = b.adaptiveVideoDecision(ps, s, dec)
		dec.ClientOpeningCopyKbps = copyPeak
	}
	return b.adaptiveVariants(ps, s, dec, hardCap)
}
