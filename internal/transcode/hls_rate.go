package transcode

import (
	"math"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// boundHLSRateLocked applies after ramp, clamp and rung decisions are resolved.
// The manifest peak includes audio and mux overhead; it cannot also be the
// video's maxrate plus an unrestricted eight-second reservoir. Fit both the
// nominal video rate and reservoir into the published peak measurement window.
func (s *Session) boundHLSRateLocked(track int, rp *runPlan) {
	if !s.boundedHLSVideo(rp.decision) || track < 0 || track >= len(s.rungs) {
		return
	}
	window := s.hlsPeakWindowLocked()
	floor := s.velaRungSwitch && velaFloorDecision(s.info, rp.decision)
	adaptive := s.adaptiveHLS && !floor
	var peak int
	if adaptive {
		peak = s.adaptivePeakBudgetLocked(track, window)
	} else {
		peak = s.rungPeakKbpsLocked(track)
	}
	if rp.budgeted {
		peak = minPositive(peak, rp.decision.BitrateKbps)
		// Reserve at least one frame of VBV buffering at the video floor.
		fps := hlsRateFrameRate(s.info)
		video := min(core.MinUploadBudgetKbps, videoBitrate(s.info, rp.decision))
		minimumPayload := float64(video) + math.Ceil(float64(video)/fps)/window.Seconds()
		minimumPayload += float64(hlsAudioPeakKbps(s.info, rp.decision))
		peak = max(peak, hlsMuxKbps(minimumPayload))
	}
	if adaptive {
		rp.rate = adaptiveHLSRate(s.info, rp.decision, rp.rate, peak, window)
	} else {
		rp.rate = boundedHLSRate(s.info, rp.decision, rp.rate, peak, window)
	}
	if floor {
		rp.rate = velaFloorRate(s.info, rp.decision, rp.rate)
	}
}

func velaFloorRate(info core.MediaInfo, d core.Decision, rate rateControl) rateControl {
	if rate.TargetKbps <= 0 {
		return rate
	}
	fps := hlsRateFrameRate(info)
	if d.H264FrameRate > 0 {
		fps = d.H264FrameRate
	}
	// Limit the burst without reducing the nominal video rate. Very slow
	// sources still need room for at least one frame.
	frame := int(math.Ceil(float64(rate.TargetKbps) / fps))
	rate.BufsizeKbps = min(rate.BufsizeKbps, max(frame, rate.TargetKbps*2/5))
	rate.Quality = false
	return rate
}

func (s *Session) boundedHLSVideo(d core.Decision) bool {
	return s.proto == core.ProtocolHLS && !s.liveInput && d.EncodesVideo(s.info) &&
		(s.container == ContainerMPEGTS || s.container == ContainerFMP4)
}

// adaptiveHLSRate gives VBR a 50% peak allowance and two seconds of target
// bits. When the delivery budget is tighter, keep the nominal target where
// possible and share the remaining headroom between maxrate and the buffer.
func adaptiveHLSRate(info core.MediaInfo, d core.Decision, rate rateControl, peak int, window time.Duration) rateControl {
	target := videoBitrate(info, d)
	maxrate := minPositive(target*3/2, rate.MaxrateKbps)
	buffer := minPositive(target*2, rate.BufsizeKbps)
	target = min(target, maxrate)
	seconds := window.Seconds()
	payload := hlsVideoPayloadKbps(info, d, peak)
	if seconds > 0 && payload > 0 {
		fps := hlsRateFrameRate(info)
		// Keep space for at least one frame when a cap forces a lower target.
		rateLimit := int(math.Floor(payload / (1 + 1/(fps*seconds))))
		if rateLimit < 1 {
			return boundedHLSRate(info, d, rate, peak, window)
		}
		target = min(target, rateLimit)
		buffer = min(buffer, target*2)
		// Share headroom using the requested VBR peak before applying the
		// one-frame ceiling to the resulting maxrate.
		headroom := payload - float64(target)
		wanted := float64(maxrate-target) + float64(buffer)/seconds
		if headroom < wanted {
			maxrate = target + int(math.Floor(float64(maxrate-target)*headroom/wanted))
		}
		maxrate = min(maxrate, rateLimit)
		buffer = min(buffer, int(math.Floor((payload-float64(maxrate))*seconds)))
	}
	rate.TargetKbps, rate.MaxrateKbps, rate.BufsizeKbps = target, maxrate, max(1, buffer)
	return rate
}

func hlsVideoPayloadKbps(info core.MediaInfo, d core.Decision, peak int) float64 {
	// The same 10% mux and 16 kbit/s allowance used by encodedHLSPeakKbps.
	return float64(peak-16)*10/11 - float64(hlsAudioPeakKbps(info, d))
}

func hlsRateFrameRate(info core.MediaInfo) float64 {
	if v := info.Video(); v != nil && v.FrameRate > 0 {
		return v.FrameRate
	}
	return 24
}

func boundedHLSRate(info core.MediaInfo, d core.Decision, rate rateControl, peak int, window time.Duration) rateControl {
	if peak <= 16 || window <= 0 {
		return rate
	}
	payload := hlsVideoPayloadKbps(info, d, peak)
	if payload <= 0 {
		return rate
	}
	video := videoBitrate(info, d)
	if rate.MaxrateKbps > 0 {
		video = min(video, rate.MaxrateKbps)
	}
	fps := hlsRateFrameRate(info)
	if d.H264FrameRate > 0 {
		fps = d.H264FrameRate
	}
	// x264 must have room for at least one frame. If necessary lower the
	// maxrate within the same budget instead of letting it enlarge the buffer.
	video = min(video, int(math.Floor(payload/(1+1/(fps*window.Seconds())))))
	if video <= 0 {
		return rate
	}
	buffer := int(math.Floor((payload - float64(video)) * window.Seconds()))
	existingBuffer := rate.BufsizeKbps
	if existingBuffer <= 0 {
		existingBuffer = videoBitrate(info, d) * 2
	}
	buffer = min(buffer, existingBuffer)
	if buffer <= 0 {
		return rate
	}
	rate.TargetKbps, rate.MaxrateKbps, rate.BufsizeKbps = video, video, buffer
	return rate
}
