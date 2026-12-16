package transcode

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	adjacentWarmWindow   = 7 * time.Second
	adjacentWarmCooldown = 25 * time.Second
	adjacentTimelineAge  = 20 * time.Second
)

type adjacentRungWarm struct {
	from, track, segment int
	planning             bool
	ctx                  context.Context
	cancel               context.CancelFunc
	run                  *run
	drained              <-chan struct{}
}

// ObservePlaybackPosition supplies the actual player clock. Segment GETs alone
// can be download probes or buffer fill and cannot establish buffered lead.
func (s *Session) ObservePlaybackPosition(position time.Duration, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if state != "playing" && state != "buffering" {
		s.playbackReportedAt = time.Time{}
		s.cancelAdjacentWarmLocked()
		return
	}
	now := s.m.now()
	s.playbackReportedAt = now
	s.playbackPosition = position
	s.playbackBuffering = state == "buffering"
	s.maybeWarmAdjacentLocked()
}

func (s *Session) maybeWarmAdjacentLocked() {
	now := s.adjacentWarmTimeLocked()
	r := s.cur
	if now.IsZero() || r.finished || !r.spec.Decision.EncodesVideo(s.info) ||
		s.deliveredTrack != r.track || s.deliveredCount < 2 || s.deliveredSeg < s.lastReq-1 ||
		s.playbackReportedAt.IsZero() {
		return
	}
	reportAge := now.Sub(s.playbackReportedAt)
	if reportAge < 0 || reportAge > adjacentTimelineAge {
		return
	}
	position := s.playbackPosition + reportAge
	buffering := s.playbackBuffering
	lead := s.segStart(s.deliveredSeg+1) - position
	up := lead >= 2*s.segDur && !buffering
	if !up && lead > s.segDur && !buffering {
		return
	}

	track := s.adjacentTrackLocked(r.track, up)
	if track < 0 {
		return
	}
	start := s.deliveredSeg
	if up {
		start++
	}
	s.queueRungWarmLocked(track, start, now)
}

// WarmRung queues a single rendition on the same spare slot as automatic
// warming. A segment GET retains ownership of any foreground switch.
func (s *Session) WarmRung(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.adaptiveHLS || s.isDASH() || s.closed {
		return "adaptive_unavailable"
	}
	now := s.adjacentWarmTimeLocked()
	if now.IsZero() || s.wantTrack != s.cur.track {
		return "warm_unavailable"
	}
	track := s.rungTrack(id)
	if track < 0 || !s.rungWithinAdaptiveCapLocked(track) ||
		!s.adaptiveRungAdmittedLocked(track) || !s.ladderSpeedAdmittedLocked(track) {
		return "variant_unavailable"
	}
	if track == s.cur.track || !s.rungs[track].decision.EncodesVideo(s.info) {
		return "warm_not_needed"
	}
	if s.videoTranscodingOff() {
		return "warm_unavailable"
	}
	// The client chose the rendition after measuring startup. Use the current
	// request clock so hints can work before two segments or a timeline report.
	return s.queueRungWarmLocked(track, max(s.cur.startSeg, s.lastReq), now)
}

func (s *Session) adjacentWarmTimeLocked() time.Time {
	r := s.cur
	if s.m == nil || s.closed || s.liveInput || s.archiveInput || s.speculative ||
		s.qualityPinned || s.shortMedia || s.sourceLimitKbps > 0 || s.plan == nil || s.total <= 0 ||
		(!s.isDASH() && s.container != ContainerFMP4 && s.container != ContainerMPEGTS) ||
		r == nil || r.stopped || r.rtx ||
		s.pausedAt.Load() != 0 || s.stoppedAt.Load() != 0 || s.inputFailed ||
		s.failedInputDrain != nil || s.headerRecovering || s.retryRecovering || s.skipProbing ||
		s.pendingStart || s.starting != nil || !s.adjacentDrainReadyLocked() || s.handoff != nil || s.adjacentWarm != nil {
		return time.Time{}
	}
	now := s.m.now()
	if now.Sub(s.lastAdjacentWarm) < adjacentWarmCooldown ||
		s.m.opts.cpuLoad != nil && s.m.opts.cpuLoad() >= vaapiHighCPU {
		return time.Time{}
	}
	return now
}

func (s *Session) queueRungWarmLocked(track, start int, now time.Time) string {
	if start >= s.total-1 || s.segmentPublishedLocked(track, start) && s.segmentPublishedLocked(track, start+1) {
		return "warm_not_needed"
	}
	ctx, cancel := context.WithTimeout(context.Background(), adjacentWarmWindow)
	slotCtx, release, err := s.m.acquirePrioritySlot(ctx, slotAdjacentRung, false)
	if err != nil {
		cancel()
		return "warm_unavailable"
	}
	work, err := s.encoder.reserve(1)
	if err != nil {
		cancel()
		release()
		return "warm_unavailable"
	}
	warm := &adjacentRungWarm{from: s.cur.track, track: track, segment: start, ctx: slotCtx, cancel: cancel}
	s.adjacentWarm, s.lastAdjacentWarm = warm, now
	go func() {
		defer work[0].finish()
		s.startAdjacentWarm(slotCtx, warm, release)
	}()
	return ""
}

func (s *Session) adjacentTrackLocked(active int, up bool) int {
	idx := active
	if s.isDASH() {
		idx = rungForDashTrack(active)
	}
	if idx < 0 || idx >= len(s.rungs) {
		return -1
	}
	var candidates []core.HLSRung
	if s.adaptiveHLS {
		candidates, _ = s.adaptiveRungsLocked()
	} else {
		rungs := s.rungsLocked()
		base := rungs[idx]
		for i, rung := range rungs {
			if rung.Codec == base.Codec && rung.DynamicRange == base.DynamicRange && !s.failedRungs[s.videoTrackForRung(i)] &&
				s.adaptiveRungAdmittedLocked(i) && s.ladderSpeedAdmittedLocked(i) {
				candidates = append(candidates, rung)
			}
		}
		candidates = core.OneEncodePerResolution(candidates)
	}
	width, height := s.rungs[idx].width, s.rungs[idx].height
	if idx == 0 && s.adaptiveHLS {
		width, height = s.adaptiveBaseSizeLocked()
	}
	current := width * height
	best, bestDelta := -1, 0
	for _, candidate := range candidates {
		next := s.rungTrack(candidate.ID)
		if next < 0 || candidate.VideoCopy {
			continue
		}
		delta := candidate.Width*candidate.Height - current
		if !up {
			delta = -delta
		}
		if delta > 0 && (best < 0 || delta < bestDelta) {
			best, bestDelta = next, delta
		}
	}
	return best
}

func (s *Session) startAdjacentWarm(ctx context.Context, warm *adjacentRungWarm, release func()) {
	defer release()
	s.mu.Lock()
	if s.adjacentWarm != warm || ctx.Err() != nil || s.closed || s.cur == nil || s.cur.track != warm.from ||
		s.wantTrack != warm.from || s.pendingStart || s.starting != nil || !s.adjacentDrainReadyLocked() ||
		s.handoff != nil || s.failedInputDrain != nil || s.headerRecovering || s.retryRecovering || s.skipProbing {
		if s.adjacentWarm == warm {
			s.cancelAdjacentWarmLocked()
		}
		s.mu.Unlock()
		return
	}
	warm.planning = true
	s.wantTrack = warm.track
	err := s.startRunAttemptLocked(ctx, warm.segment, false, false, false, false, nil, nil, warm)
	if warm.planning {
		s.wantTrack = warm.from
	}
	if err != nil || warm.run == nil {
		if s.adjacentWarm == warm {
			s.cancelAdjacentWarmLocked()
		}
		if warm.drained == nil {
			warm.drained = s.reaping
		}
	}
	s.broadcastLocked()
	s.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-s.encoder.cancel:
	}
	s.mu.Lock()
	if s.adjacentWarm == warm {
		s.cancelAdjacentWarmLocked()
	}
	drained := warm.drained
	s.mu.Unlock()
	if drained != nil {
		<-drained
	}
}

// A matching GET can wait for an overlapping launch, then take ownership of
// its encoder and all already published output on the shared segment clock.
func (s *Session) claimAdjacentWarmLocked(track, segment int) (pending bool) {
	warm := s.adjacentWarm
	if warm == nil || warm.track != track || segment < warm.segment || segment > warm.segment+2 {
		return false
	}
	if warm.ctx.Err() != nil {
		s.cancelAdjacentWarmLocked()
		return false
	}
	if warm.run == nil {
		return true
	}
	if warm.run.finished || warm.run.stopped || s.pendingStart ||
		segment < warm.run.next() && !s.segmentPublishedLocked(track, segment) {
		s.cancelAdjacentWarmLocked()
		return false
	}
	if warm.run.paused {
		if err := warm.run.proc.Resume(); err != nil {
			s.cancelAdjacentWarmLocked()
			return false
		}
		warm.run.paused = false
	}
	s.adjacentWarm = nil
	s.stopCurrentRunLocked()
	warm.drained = s.reaping
	s.cur, s.wantTrack, s.resumeAt = warm.run, track, -1
	s.runSeq = warm.run.seq
	s.deliveredCount = 0
	s.endSeg = -1
	s.log.Debug("using warmed rendition", "track", track, "segment", segment)
	warm.cancel()
	s.broadcastLocked()
	return false
}

func (s *Session) cancelAdjacentWarmLocked() {
	warm := s.adjacentWarm
	if warm == nil {
		return
	}
	s.adjacentWarm = nil
	warm.cancel()
	if warm.run != nil {
		active := s.cur
		s.cur = warm.run
		s.stopCurrentRunLocked()
		s.cur = active
		warm.drained = s.reaping
	}
	s.broadcastLocked()
}

func (s *Session) adjacentDrainReadyLocked() bool {
	if s.reaping != nil {
		select {
		case <-s.reaping:
			s.reaping = nil
		default:
			return false
		}
	}
	return true
}
