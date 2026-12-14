package transcode

import (
	"context"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
)

var errNoContinuation = errors.New("The graphics processor cannot keep this video playing right now.")

type continuationAttempt struct {
	route  hardwareRoute
	height int
}

const lowerQualityForCapacity = "Playing at a lower quality because the graphics processor is busy."

func (m *Manager) managesContinuation(hw *hardwareState, spec runSpec) bool {
	if _, ok := m.runner.(hardwareRunner); !ok || enhancementSelected(spec.Decision) {
		return false
	}
	for _, device := range hw.devices() {
		spec.Accel, spec.Features = device.hw, device.feat
		if spec.usesHW() {
			return true
		}
	}
	return false
}

// Try the same format and range at successively smaller picture sizes. The
// requested quality is the ceiling. Ordinary CPU-only configurations keep
// their existing encode path. The VA-API speed cache measures tone mapping
// paired with hardware encode, so it cannot qualify a software video encoder.
func (m *Manager) reserveContinuation(ctx context.Context, root *hardwareState, spec runSpec, busy map[continuationAttempt]bool, session string, smaller, pinned bool, prepare func(*runSpec, *hardwareState)) (*hardwareState, runSpec, error) {
	guard := m.runner.(hardwareRunner)
	_, height := decisionOutputSize(spec.Info.Video(), spec.Decision)
	if spec.Target != nil {
		height = spec.Target.height
	}
	for i, limit := range []int{height, 1440, 1080, 720, 480, 360} {
		if i != 0 {
			if !smaller || limit >= height {
				continue
			}
			spec.Target = nil
			spec.Decision.MaxHeight = limit
			spec.Decision.BitrateKbps = min(decisionTotalKbps(spec.Info, spec.Decision), bitrateCeiling(limit, spec.Decision.VideoCodec)+decisionAudioKbps(spec.Info, spec.Decision))
			spec.Decision.Reason = lowerQualityForCapacity
			spec.Rate = rateControl{}
		}
		skip := make(map[hardwareRoute]bool)
		contended := false
		outputHeight := spec.hardwareLoad().height
		for attempt := range busy {
			if attempt.height == outputHeight {
				skip[attempt.route] = true
				contended = true
			}
		}
		for {
			hw, picked := m.pickRunHardware(root, spec, skip, session, prepare, &contended)
			if !picked.usesHW() {
				if i == 0 && (!contended || pinned) {
					picked.hardwareReservation = nil
					if contended {
						picked.hardwareSkipReason = "Keeping the selected quality because the graphics processor is busy."
					}
					return hw, picked, ctx.Err()
				}
				break
			}
			encoder, _ := picked.videoEncoder()
			cmd := Command{
				Args:           append(planVideo(picked, picked.Info.Video()).inputArgs, "-c:v", encoder),
				hardwareDevice: picked.Accel.Device, hardwareLoad: picked.hardwareLoad(), hardwareTry: true,
			}
			if held := picked.hardwareReservation; held != nil {
				device, budget, weight := hardwareCommand(cmd)
				guard.gate.mu.Lock()
				fits := held.fitsLocked(cmd, device, budget, weight)
				if fits {
					held.extendLocked(cmd, weight)
				}
				guard.gate.mu.Unlock()
				if fits {
					return hw, picked, nil
				}
			}
			res, err := guard.gate.acquire(ctx, cmd, guard.log)
			if err == nil && res != nil {
				res.route = routeFor(picked.Accel)
				picked.hardwareReservation = res
				return hw, picked, nil
			}
			if ctx.Err() != nil {
				return root, spec, ctx.Err()
			}
			contended = contended || errors.Is(err, errHardwareCapacity) && !errors.Is(err, errHardwareCoolingDown)
			skip[routeFor(picked.Accel)] = true
		}
	}
	return root, spec, errNoContinuation
}

func (s *Session) releaseContinuationLocked() {
	s.continuation.release()
	s.continuation = nil
}

// Record device capacity loss with the current playback, independent of source
// failover. Reopening a different file cannot restore the lost device.
func (s *Session) notifyCapacityFailureLocked(seg int, err error) {
	s.log.Warn(err.Error(), "segment", seg)
	s.diagnosticLocked(core.HLSDiagnosticRecord{Resource: "encoder", Error: err.Error()})
	if observe := s.m.opts.onEncoder; observe != nil {
		observe(s.id, false, err.Error())
	}
}
