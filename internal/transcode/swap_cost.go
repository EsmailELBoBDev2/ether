package transcode

import "github.com/braedonsaunders/ether/internal/core"

// SwapVideoCost orders replacements for a failed copy by the work required
// to continue the representation the client opened.
type SwapVideoCost int

const (
	SwapVideoCopy SwapVideoCost = iota
	SwapVideoEncode
	SwapVideoUnknown
	SwapVideoSoftwareUHD
)

func (s *Session) SwapVideoCost(info core.MediaInfo) SwapVideoCost {
	s.mu.Lock()
	defer s.mu.Unlock()
	if info.Estimated {
		return SwapVideoUnknown
	}
	next := s.replacementDecisionLocked(info)
	if !next.EncodesVideo(info) {
		return SwapVideoCopy
	}
	if s.softwareUHDReplacementLocked(info, next) {
		return SwapVideoSoftwareUHD
	}
	return SwapVideoEncode
}

func (s *Session) replacementDecisionLocked(info core.MediaInfo) core.Decision {
	next := adaptToContract(s.audioMatchBaseDecision(), s.info, info, s.container, s.contract)
	if s.isDASH() {
		next = dashDecision(info, next)
	}
	return next
}

// softwareUHDReplacementLocked uses the original target because a short
// widescreen source can still be encoded to the taller delivered picture.
func (s *Session) softwareUHDReplacementLocked(info core.MediaInfo, next core.Decision) bool {
	if info.Video() == nil || !next.EncodesVideo(info) {
		return false
	}
	spec := runSpec{Info: info, Decision: next, Target: s.contract}
	pic := spec.hardwareLoad()
	if core.ResolutionTier(pic.width, pic.height) < 2160 {
		return false
	}
	hw := s.hardware()
	if !s.forceCPU {
		for _, dev := range hw.devices() {
			if s.gpuFailover.failed[routeFor(dev.hw)] || s.failedRungRoutes[0][routeFor(dev.hw)] {
				continue
			}
			spec.Accel, spec.Features = dev.hw, s.featuresForLocked(dev)
			cmd := continuationCommand(spec)
			if spec.usesHardwarePipeline() && graphFailure(spec) == nil && s.m.hardwareAvailable(cmd) {
				return false
			}
		}
	}
	return true
}

func (s *Session) canResizeReplacementLocked() bool {
	return s.contract == nil && !s.isDASH() && !s.staticTSQuality &&
		(s.container == ContainerMPEGTS || s.container == ContainerFMP4)
}

// ReplacementRestartHeight gives playback the lower starting rung when the
// current playlist cannot advertise a new picture format at a boundary.
func (s *Session) ReplacementRestartHeight(info core.MediaInfo) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveInput || info.Estimated || s.videoTranscodingOff() || s.canResizeReplacementLocked() {
		return 0
	}
	next := s.replacementDecisionLocked(info)
	if !s.softwareUHDReplacementLocked(info, next) {
		return 0
	}
	return s.softwareReplacementDecisionLocked(info, next).MaxHeight
}

func (s *Session) softwareReplacementDecisionLocked(info core.MediaInfo, next core.Decision) core.Decision {
	spec := runSpec{Info: info, Decision: next, Accel: core.HWAccel{Name: AccelNone}, Features: s.hardware().feat, SoftwareDecode: true}
	// Start software recovery at a conservative rung. Retain the codec for
	// an in-place handoff and use existing workload samples to step lower.
	spec = lowerEncodeSpec(spec, nextEncodeHeight(1080), lowerQualityForSpeed)
	if picked, err := s.m.autoSoftwareQuality(spec, false); err == nil {
		return picked.Decision
	}
	return spec.Decision
}
