package livetv

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"time"
)

// One cursor per input rendition keeps demuxed audio and video on their own
// provider clocks. These positions are only used by plugin-fed owned relays.
type relaySourcePositions struct {
	video sourcePosition
	audio []sourcePosition
}

func (h *hlsInput) rememberRenewalWindow(l *hlsList, body []byte, m *hlsMedia) {
	if h.g.refreshable && h.g.ownedRelay.Load() && l.renewalEnd.body == nil {
		l.renewalWindow, _ = parseMediaPlaylist(body, m.base)
		l.renewalBody, l.renewalMedia = body, m
	}
}

// deliveredForRenewal records complete responses only. A failed request or
// speculative prefetch cannot advance the splice point.
func (h *hlsInput) deliveredForRenewal(raw string, digest [sha256.Size]byte, length, offset int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.lists {
		for _, seg := range l.renewalWindow.segments {
			if seg.uri == raw && seg.rangeLen == length && seg.rangeOff == offset &&
				(!l.renewalPosition.valid || seg.msn >= l.renewalPosition.segment.msn) {
				l.renewalPosition = sourcePosition{segment: seg, valid: true, hasMSN: l.renewalWindow.hasSequence, digest: digest}
			}
		}
	}
}

// sealRenewal ends the old input at the last segment its muxer has read.
// The muxer can flush its open cut from those bytes while the timeline keeps
// publishing its queued media. Never let it fetch another live window after
// the replacement's splice point has been set.
func (h *hlsInput) sealRenewal() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	sealed := false
	for _, l := range h.lists {
		m := l.renewalMedia
		if m == nil || !l.renewalPosition.valid {
			continue
		}
		last := l.renewalPosition.segment.msn
		// Leave one prior segment in the window. A reader already beyond
		// the last segment sees ENDLIST and flushes its remaining packets.
		floor := max(m.seq, last-1)
		if last < floor {
			continue
		}
		body := m.windowLimit(floor, int(last-floor+1))
		if body == nil {
			body = l.renewalBody
		}
		body = append(append([]byte(nil), body...), "\n#EXT-X-ENDLIST\n"...)
		l.renewalEnd = hlsAlignedSnap{body: shiftMediaSequence(body, l.seqShift), base: m.base}
		sealed = true
	}
	return sealed
}

func (h *hlsInput) renewalPositions() relaySourcePositions {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out relaySourcePositions
	if h.demux.videoURL != "" {
		if l := h.lists[h.demux.videoURL]; l != nil {
			out.video = l.renewalPosition
		}
		for _, raw := range h.demux.audioURLs {
			var pos sourcePosition
			if l := h.lists[raw]; l != nil {
				pos = l.renewalPosition
			}
			out.audio = append(out.audio, pos)
		}
		return out
	}
	for _, l := range h.lists {
		if l.renewalPosition.valid {
			return relaySourcePositions{video: l.renewalPosition}
		}
	}
	return out
}

func (p *relayProducer) drainForRenewal(ctx context.Context, h *hlsInput) relaySourcePositions {
	if h.sealRenewal() {
		// Keep the handoff bounded even if the source stopped before ffmpeg
		// could flush. The existing reserve covers the drain in normal use.
		wait := min(max(p.tl.targetDuration(), 2*time.Second), 5*time.Second)
		drain, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		for drain.Err() == nil {
			if _, err := p.ingest.step(drain); err != nil || !sleepCtx(drain, 100*time.Millisecond) {
				break
			}
		}
	}
	return h.renewalPositions()
}

// prepareRenewal sets all reader floors before FFmpeg sees the new grant.
// Waiting for a segment after the splice avoids exposing a replay window or
// making FFmpeg open an empty playlist during a token-only refresh.
func (s *Service) prepareRenewal(ctx context.Context, g *inputGrant, sniffed *cachedManifest, positions relaySourcePositions) error {
	if g == nil {
		return errOriginStalled
	}
	root := g.rootURL()
	cm := g.peekManifest(root)
	if cm == nil {
		cm = sniffed
	}
	if cm == nil || !cm.hls {
		return nil // continuous or non-HLS input
	}
	type rendition struct {
		raw  string
		last sourcePosition
	}
	renditions := []rendition{{root, positions.video}}
	if cm.isMaster {
		master := parseMasterPlaylist(cm.body, cm.base)
		v, ok := pickVariant(master, g.variantCaps)
		if !ok {
			return errMasterSource
		}
		renditions[0].raw = v.uri
		for i, raw := range master.audioGroupURIs(v.audio, v.uri) {
			var last sourcePosition
			if i < len(positions.audio) {
				last = positions.audio[i]
			}
			renditions = append(renditions, rendition{raw, last})
		}
	}

	h := g.hlsState()
	for _, r := range renditions {
		var seed *cachedManifest
		if !cm.isMaster {
			seed = cm
		}
		floor, err := s.waitRenewalFloor(ctx, g, r.raw, seed, r.last)
		if err != nil {
			return err
		}
		h.mu.Lock()
		l := h.ensureListLocked(r.raw)
		l.floor, l.resumed = floor, true
		h.mu.Unlock()
	}
	g.renewalBacklog.Store(true)
	return nil
}

func (s *Service) waitRenewalFloor(ctx context.Context, g *inputGrant, raw string, seed *cachedManifest, last sourcePosition) (int64, error) {
	origin, headers, public := g.requestScope()
	o := &providerOrigin{s: s, policy: g.policy, source: origin, headers: headers, public: public}
	var floor int64
	floorKnown := false
	for ctx.Err() == nil {
		var body []byte
		var base *url.URL
		if seed != nil {
			body, base = seed.body, seed.base
			seed = nil
		} else {
			r := s.fetchRelayPlaylist(ctx, g, raw)
			if r.err != nil {
				return 0, r.err
			}
			if !r.hls {
				return 0, providerResponseError(r.status)
			}
			body, base = r.body, r.base
		}
		m, ok := parseMediaPlaylist(body, base)
		if !ok {
			return 0, errMasterSource
		}
		if len(m.segments) > 0 {
			if !floorKnown {
				probe, cancel := context.WithTimeout(ctx, 2*time.Second)
				match := matchRenewal(probe, last, m, func(ctx context.Context, seg playlistSegment) [sha256.Size]byte {
					data, err := o.get(ctx, seg.uri, seg.rangeLen, seg.rangeOff)
					if err != nil {
						return [sha256.Size]byte{}
					}
					return sha256.Sum256(data)
				})
				cancel()
				floor = m.segments[0].msn + int64(match.from)
				// If this endpoint is still serving an older timestamped
				// window, keep comparing dates until it reaches the splice.
				tail := m.segments[len(m.segments)-1]
				floorKnown = !match.matched || last.segment.pdt.IsZero() || tail.pdt.IsZero() ||
					!tail.pdt.Add(tail.dur).Before(last.segment.pdt.Add(last.segment.dur-renewalClockSlop))
			}
			if floorKnown && m.segments[len(m.segments)-1].msn >= floor {
				if raw == g.rootURL() {
					g.mu.Lock()
					g.manifest = newCachedManifest(raw, body, base, true)
					g.mu.Unlock()
				}
				return floor, nil
			}
		}
		if m.ended {
			return 0, errOriginEnded
		}
		if !sleepCtx(ctx, 300*time.Millisecond) {
			break
		}
	}
	return 0, firstErr(ctx.Err(), errors.New("renewed live playlist did not advance"))
}
