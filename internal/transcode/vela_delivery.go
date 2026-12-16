package transcode

import (
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type velaRead struct {
	end            time.Time
	lead           time.Duration
	track, segment int
	kbps           int
	epoch          uint64
}

// noteVelaReadLocked uses independent, unpaced, full reads of ready media.
// The player owns rendition selection. Prepare the viable next boundary on
// the spare slot, and keep serving the foreground while it gets there.
func (s *Session) noteVelaReadLocked(req pullRequest, end time.Time, t, n int, d segmentDeliveryResult) int {
	if s.velaOpening == nil || d.accepted < goodputMinBytes || d.duration < goodputMinDur ||
		req.epoch != s.clientPullEpoch || t != s.wantTrack || req.at.IsZero() ||
		s.cur == nil || s.cur.track != t || s.plan == nil {
		return 0
	}
	previous := s.velaLastRead
	if previous.epoch == req.epoch && previous.track == t && !previous.end.IsZero() &&
		(n <= previous.segment || req.at.Before(previous.end)) {
		return 0
	}
	kbps := int(float64(d.accepted) * 8 / d.duration.Seconds() / 1000)
	if !core.ValidClientThroughput(float64(kbps) * 1000) {
		return 0
	}
	s.velaLastRead = velaRead{end, -1, t, n, kbps, req.epoch}
	reportAge := s.m.now().Sub(s.playbackReportedAt)
	if s.playbackReportedAt.IsZero() || reportAge < 0 || reportAge > adjacentTimelineAge ||
		n+1 >= s.total || d.revision != s.cur.seq {
		return kbps
	}
	position := s.playbackPosition + s.velaOpening.EpisodeOffset
	if !s.playbackBuffering {
		position += reportAge
	}
	lead := s.segStart(n+1) - position
	s.velaLastRead.lead = lead
	// Project delivery time at the next boundary using the observed media
	// bytes per second and the actual write time of this full fragment.
	projected := time.Duration(float64(d.duration) * float64(s.plan.Dur(n+1)) / float64(s.plan.Dur(n)))
	down := s.playbackBuffering || projected > s.plan.Dur(n+1) && lead <= projected+2*time.Second
	up := !down && previous.epoch == req.epoch && previous.track == t &&
		n == previous.segment+1 && req.at.Sub(previous.end) <= adjacentTimelineAge &&
		previous.kbps > 0 && previous.lead >= 0 && lead > previous.lead && lead >= 2*time.Second
	if !down && !up {
		return kbps
	}
	if up {
		kbps = min(kbps, previous.kbps)
	}
	s.prepareVelaBoundaryLocked(t, n+1, kbps, lead, down)
	return s.velaLastRead.kbps
}

func (s *Session) prepareVelaBoundaryLocked(track, segment, kbps int, lead time.Duration, down bool) {
	if source := s.velaOpening.SourceRouteKbps; source > 0 {
		kbps = min(kbps, source)
	}
	rungs, _ := s.adaptiveRungsLocked()
	current := s.rungPeakKbpsLocked(track)
	target := -1
	for _, r := range rungs {
		peak := (r.Bandwidth + 999) / 1000
		if r.VideoCopy || peak*6 > kbps*5 || (down && peak >= current) || (!down && peak <= current) {
			continue
		}
		candidate := s.rungTrack(r.ID)
		if candidate >= 0 && (target < 0 || betterVelaOpening(s.rungs[candidate], s.rungs[target])) {
			target = candidate
		}
	}
	if target < 0 {
		return
	}
	if s.segmentPublishedLocked(target, segment) && (!hasInitSegment(s.container) || s.initFileLocked(target) != "") {
		return
	}
	if !down {
		speed, _ := s.ladderRungSpeedLocked(target)
		if speed < ladderAdmissionSpeed || lead < 2*time.Second+time.Duration(float64(s.plan.Dur(segment))/speed) {
			return
		}
	}
	now, reason := s.adjacentWarmTimeLocked(true, nil)
	if reason != "" {
		return
	}
	if reason, _ := s.queueRungWarmLocked(target, segment, now, automaticRungWarm); reason == "" {
		s.log.Debug("Vela prepared boundary rendition", "from", s.rungs[track].id,
			"to", s.rungs[target].id, "segment", segment, "down", down, "deliveryKbps", kbps)
	}
}
