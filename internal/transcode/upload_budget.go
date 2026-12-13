package transcode

import (
	"os"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/sockerr"
)

// RemoteDeliveryEvent reports one completed media-segment delivery write phase
// so the upload budget estimator can passively measure link upload throughput
// and TCP send congestion from real remote streams.
type RemoteDeliveryEvent struct {
	SessionID        string
	RemoteAddr       string
	Bytes            int64
	Duration         time.Duration
	SegDuration      time.Duration
	MediaBitrateKbps int
	TCPBacklogBytes  int
	TCPStall         sockerr.TCPStallKind
	BufferFilling    bool
}

// SetRemoteDeliveryObserver installs an optional callback invoked after
// completed non-loopback media segment deliveries.
func (m *Manager) SetRemoteDeliveryObserver(fn func(RemoteDeliveryEvent)) {
	if m == nil {
		return
	}
	if fn == nil {
		m.remoteDelivery.Store(nil)
		return
	}
	m.remoteDelivery.Store(&fn)
}

func (m *Manager) notifyRemoteDelivery(ev RemoteDeliveryEvent) {
	if m == nil {
		return
	}
	if ptr := m.remoteDelivery.Load(); ptr != nil && *ptr != nil {
		(*ptr)(ev)
	}
}

// AdaptiveBudgetInfo returns the ladder rung bitrates (kbps, descending), the
// currently applied budget cap (0 = uncapped), and whether sessionID supports
// mid-stream adaptive budget stepping.
func (m *Manager) AdaptiveBudgetInfo(sessionID string) (rungsKbps []int, currentCapKbps int, adaptive bool) {
	if m == nil || sessionID == "" {
		return nil, 0, false
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	m.mu.Unlock()
	if s == nil {
		return nil, 0, false
	}
	return s.AdaptiveBudgetInfo()
}

// SetSessionBudgetCap applies (or clears when capKbps <= 0) a dynamic shared
// upload budget cap on a running adaptive HLS session.
func (m *Manager) SetSessionBudgetCap(sessionID string, capKbps int) (applied bool, rungID string) {
	if m == nil || sessionID == "" {
		return false, ""
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	m.mu.Unlock()
	if s == nil {
		return false, ""
	}
	return s.SetBudgetCapKbps(capKbps)
}

// SessionBudgetStatus returns the active budget cap (kbps), whether a budget
// cap is active, and the active stepped rung id (if any) for sessionID.
func (m *Manager) SessionBudgetStatus(sessionID string) (capKbps int, active bool, rungID string) {
	if m == nil || sessionID == "" {
		return 0, false, ""
	}
	m.mu.Lock()
	s := m.sessions[sessionID]
	m.mu.Unlock()
	if s == nil {
		return 0, false, ""
	}
	return s.BudgetStatus()
}

// AdaptiveBudgetInfo reports ladder rung bitrates (descending) and whether
// this session can step down/up mid-stream for the shared upload budget.
func (s *Session) AdaptiveBudgetInfo() (rungsKbps []int, currentCapKbps int, adaptive bool) {
	rungsKbps, currentCapKbps, _, adaptive = s.BudgetRateOptions()
	return rungsKbps, currentCapKbps, adaptive
}

// BudgetRateOptions includes whether an encoded track can be held above a
// quality floor when the next discrete rung falls below it.
func (s *Session) BudgetRateOptions() (rungsKbps []int, currentCapKbps int, canClamp, adaptive bool) {
	if s == nil {
		return nil, 0, false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.supportsBudgetSteppingLocked() {
		return nil, 0, false, false
	}
	tracks := s.rungs
	if s.container == ContainerFMP4 {
		activeTrack := s.budgetTrackLocked()
		tracks = tracks[activeTrack : activeTrack+1]
	}
	rungs := make([]int, 0, len(tracks))
	for _, r := range tracks {
		if r.avgKbps > 0 {
			rungs = append(rungs, r.avgKbps)
		}
		canClamp = canClamp || r.decision.EncodesVideo(s.info)
	}
	return rungs, s.budgetCapKbps, canClamp, true
}

func (s *Session) budgetTrackLocked() int {
	if s.wantTrack >= 0 && s.wantTrack < len(s.rungs) {
		return s.wantTrack
	}
	return 0
}

// BudgetStatus reports the session's active shared upload budget cap.
func (s *Session) BudgetStatus() (capKbps int, active bool, rungID string) {
	if s == nil {
		return 0, false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.budgetCapKbps <= 0 {
		return 0, false, ""
	}
	if s.budgetRung > 0 && s.budgetRung < len(s.rungs) {
		rungID = s.rungs[s.budgetRung].id
	}
	return s.budgetCapKbps, true, rungID
}

func (s *Session) supportsBudgetSteppingLocked() bool {
	if s.closed || s.adaptiveHLS || s.liveInput || s.proto != core.ProtocolHLS || len(s.rungs) == 0 {
		return false
	}
	if s.videoTranscodingOff() {
		return false
	}
	switch s.container {
	case ContainerMPEGTS:
		// MPEG-TS carries SPS/PPS inline so stepping between rungs or clamping
		// bitrate mid-stream is decoder-safe.
		return len(s.rungs) > 1 || s.rungs[0].decision.EncodesVideo(s.info)
	case ContainerFMP4:
		// For fMP4, init.mp4 fixes the codec/resolution; only already-encoded
		// tracks can smoothly vary their bitrate without invalidating init.mp4.
		return s.rungs[s.budgetTrackLocked()].decision.EncodesVideo(s.info)
	default:
		return false
	}
}

// SetBudgetCapKbps steps a running adaptive HLS session down when capKbps > 0
// tightens its allowance and back up when capKbps widens or clears (0).
// Cached media is invalidated and the encoder stops until the next request
// needs media at the new bitrate or rung.
func (s *Session) SetBudgetCapKbps(capKbps int) (applied bool, rungID string) {
	return s.SetBudgetCapWithFloor(capKbps, 0)
}

// SetBudgetCapWithFloor applies a cap while preserving the controller's
// minimum output quality. An encoded track can be clamped across a rung gap.
func (s *Session) SetBudgetCapWithFloor(capKbps, floorKbps int) (applied bool, rungID string) {
	if s == nil {
		return false, ""
	}
	if capKbps < 0 {
		capKbps = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.supportsBudgetSteppingLocked() {
		return false, ""
	}

	baseTrack := 0
	if s.container == ContainerFMP4 {
		baseTrack = s.budgetTrackLocked()
	}
	baseAvg := s.rungs[baseTrack].avgKbps
	newCap := capKbps
	if newCap > 0 && baseAvg > 0 && newCap >= baseAvg {
		newCap = 0
	}

	targetRung, feasible := s.budgetRungForCapLocked(newCap, floorKbps)
	if !feasible {
		return false, ""
	}

	if s.budgetCapKbps == newCap && s.budgetRung == targetRung {
		return false, ""
	}

	s.budgetCapKbps = newCap
	s.budgetRung = targetRung
	if targetRung > 0 && targetRung < len(s.rungs) {
		rungID = s.rungs[targetRung].id
	} else if len(s.rungs) > 0 {
		rungID = s.rungs[0].id
	}

	if s.pendingStart {
		// A launch outside the lock may already hold the old plan.
		s.runSeq++
		s.pendingStart = false
	}
	s.stopRunForLocked("upload budget")
	s.resumeAt = -1

	// Retire every rendition's cached media, including behind the playhead.
	// A seek can request any segment again. The new paths also separate RAM
	// cache keys and isolate late writes from the stopped encoder.
	for t, done := range s.done {
		for n := range done {
			_ = os.Remove(s.trackSegPath(t, n))
		}
		clear(done)
	}
	s.budgetGeneration++
	s.segSizes = nil
	s.replayKey, s.replaySegments = [32]byte{}, nil
	if s.changed != nil {
		s.broadcastLocked()
	}
	return true, rungID
}

// budgetRungForCapLocked finds a floor-safe MPEG-TS rung. If the ladder
// has a gap, hold the lowest higher encoded track and clamp its bitrate.
func (s *Session) budgetRungForCapLocked(capKbps, floorKbps int) (int, bool) {
	if capKbps == 0 || s.container != ContainerMPEGTS || len(s.rungs) == 1 {
		return 0, true
	}
	clamp := -1
	for i, r := range s.rungs {
		if r.avgKbps <= 0 || r.avgKbps < floorKbps {
			continue
		}
		if r.avgKbps <= capKbps {
			return i, true
		}
		if r.decision.EncodesVideo(s.info) {
			clamp = i
		}
	}
	if floorKbps == 0 {
		return len(s.rungs) - 1, true
	}
	// Copy-only tracks cannot honor the requested rate across a rung gap.
	return clamp, clamp >= 0
}

// applyBudgetDecisionLocked overlays the active shared upload budget cap onto
// track t's decision while preserving container decoder invariants.
func (s *Session) applyBudgetDecisionLocked(t int, d core.Decision) core.Decision {
	if s.budgetCapKbps <= 0 || s.isDASH() {
		return d
	}
	stepped := s.container == ContainerMPEGTS && s.budgetRung > t && s.budgetRung < len(s.rungs)
	if stepped {
		d = s.rungs[s.budgetRung].decision
	}
	if stepped {
		d.Reason = core.UploadBudgetReason(s.budgetCapKbps)
	}
	return s.limitBudgetDecisionLocked(d)
}

// limitBudgetDecisionLocked caps the resolved decision without replacing it
// with a ladder rung. Run-specific changes such as a tighter clamp still apply.
func (s *Session) limitBudgetDecisionLocked(d core.Decision) core.Decision {
	if s.budgetCapKbps > 0 && !s.isDASH() && d.EncodesVideo(s.info) {
		if capKbps := max(300, s.budgetCapKbps); d.BitrateKbps == 0 || d.BitrateKbps > capKbps {
			d.BitrateKbps = capKbps
			d.Reason = core.UploadBudgetReason(s.budgetCapKbps)
		}
	}
	return d
}
