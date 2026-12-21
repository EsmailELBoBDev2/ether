package livetv

import (
	"fmt"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// A library channel's picture has two parts. The baseline is what every host
// always gets: it depends only on the host having a hardware backend and on the
// viewer's limits. The upgrade is a better full-quality rendition for viewers
// without a lower limit, offered only where the host has proven room for it.
// Limited viewers keep their baseline renditions, so they share encoders
// exactly as they do without an upgrade.

const (
	baselineSoftwareKbps = 3000 // 720p, and the source limit of a host without hardware
	baselineHardwareKbps = 6000 // 1080p, and the source limit of a host with hardware
)

// libraryUpgradesReady keeps every library channel on its baseline picture
// until an upgrade can be reserved against, and yield to, other encoding work.
const libraryUpgradesReady = false

// baselineFull is the baseline's working height and full bitrate.
func baselineFull(hardware bool) (height, kbps int) {
	if hardware {
		return 1080, baselineHardwareKbps
	}
	return 720, baselineSoftwareKbps
}

// baselineRendition is one viewer's baseline rendition.
func baselineRendition(hardware bool, caps core.ClientCaps) (height, kbps int) {
	full, _ := baselineFull(hardware)
	height = full
	if caps.MaxHeight > 0 && caps.MaxHeight < full {
		height = 480
		if full == 1080 && caps.MaxHeight >= 720 {
			height = 720
		}
	}
	kbps = 3000
	if height == 1080 {
		kbps = 6000
	}
	if height == 480 {
		kbps = 1500
	}
	if caps.MaxBitrateKbps > 0 && caps.MaxBitrateKbps < kbps {
		kbps = caps.MaxBitrateKbps
		if height == 1080 {
			height = 720
		} else {
			height = 480
		}
	}
	return height, kbps
}

// libraryPicture is a library channel's working height, its full-quality
// bitrate, and what keeps it there.
type libraryPicture struct {
	height, kbps int
	upgraded     bool // better than the baseline
	limit        core.ChannelPictureLimit
	reason       string
}

// rendition is one viewer's rendition of a channel showing p: the upgrade when
// their limits allow all of it, their baseline rendition otherwise.
func (p libraryPicture) rendition(hardware bool, caps core.ClientCaps) (height, kbps int) {
	height, kbps = baselineRendition(hardware, caps)
	fullHeight, fullKbps := baselineFull(hardware)
	if p.upgraded && height == fullHeight && kbps == fullKbps &&
		(caps.MaxHeight <= 0 || caps.MaxHeight >= p.height) &&
		(caps.MaxBitrateKbps <= 0 || caps.MaxBitrateKbps >= p.kbps) {
		return p.height, p.kbps
	}
	return min(height, p.height), kbps
}

// Software cost of a library channel, in cores at 30 fps. The live chain's 2.0
// cores at 1080p split into decode and scaling, which hardware encoding leaves
// on the CPU, and the encode itself. A programme change briefly runs a second
// decoder.
const (
	libraryDecodeCores = steadyHardwareCores1080p30
	libraryEncodeCores = steadySoftwareCores1080p30 - steadyHardwareCores1080p30
)

func librarySoftwareCost(heights ...int) float64 {
	cost := 2 * libraryDecodeCores
	for _, h := range heights {
		cost += libraryEncodeCores * float64(h*h) / (1080 * 1080)
	}
	return cost
}

// libraryLoad is the modelled software cost of every running output: library
// channels by the renditions they encode, others by their working picture.
func (r *broadcastRegistry) libraryLoad() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	load := 0.0
	for _, b := range r.outputs {
		b.mu.Lock()
		switch {
		case b.closed:
		case b.providerBacked:
			load += steadyCost(b.format, false)
		default:
			heights := make([]int, 0, len(b.renditions))
			for _, rendition := range b.renditions {
				heights = append(heights, min(rendition.height, b.format.Height))
			}
			if len(heights) == 0 {
				heights = append(heights, b.format.Height)
			}
			load += librarySoftwareCost(heights...)
		}
		b.mu.Unlock()
	}
	return load
}

// newLibraryPicture chooses the picture of a channel that is about to start.
func (s *Service) newLibraryPicture(upgrades bool) libraryPicture {
	if s.steadyHardware() {
		p := libraryPicture{height: 1080, kbps: baselineHardwareKbps, limit: core.ChannelPictureUntested,
			reason: "1080p: this computer hasn't been tested for 4K yet."}
		hw := s.transcoder().HWAccel()
		if !slices.Contains(hw.Encoders, "h264_"+hw.Name) {
			p.limit, p.reason = core.ChannelPictureEncoder, "1080p: this computer's graphics chip can't encode this video, so its processor does."
			return p
		}
		if upgrades {
			p.kbps, p.upgraded = steadyBitrateFloor(1080), true
		}
		return p
	}
	p := libraryPicture{height: 720, kbps: baselineSoftwareKbps, limit: core.ChannelPictureEncoder,
		reason: "720p: this computer's processor may not keep up with 1080p."}
	capacity, ok := s.transcoder().(interface {
		ContinuousBudget() (cores float64, hardware bool)
		ContinuousBudgetKnown() bool
	})
	if !upgrades || !ok || !capacity.ContinuousBudgetKnown() {
		return p
	}
	if s.broadcasts.steadyStrained() {
		p.limit, p.reason = core.ChannelPictureBusy, "720p: this computer was busy when the channel started."
		return p
	}
	budget, _ := capacity.ContinuousBudget()
	load := s.broadcasts.libraryLoad()
	switch {
	// Leave room for one more channel: a running picture is not taken back.
	case load+librarySoftwareCost(1080)+librarySoftwareCost(720) <= budget:
		p.height, p.kbps, p.upgraded = 1080, steadyBitrateFloor(1080), true
		p.limit, p.reason = core.ChannelPictureUntested, "1080p: this computer hasn't been tested for 4K yet."
	case load+librarySoftwareCost(720) <= budget:
		p.kbps, p.upgraded = steadyBitrateFloor(720), true
		if load > 0 && librarySoftwareCost(1080)+librarySoftwareCost(720) <= budget {
			p.limit, p.reason = core.ChannelPictureBusy, "720p: other channels are already using this computer's processor."
		}
	}
	return p
}

// libraryPictureFor is the picture of the running output for key, or of a new
// one.
func (s *Service) libraryPictureFor(key broadcastKey) (libraryPicture, transcode.RawFormat) {
	if running := s.broadcasts.running(key); running != nil && running.picture.height > 0 {
		return running.picture, running.format
	}
	p := s.newLibraryPicture(libraryUpgradesReady)
	return p, transcode.RawFormat{Width: p.height * 16 / 9, Height: p.height, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: s.broadcastPixelFormat()}
}

// ChannelPicture reports the best picture a running library channel sends and
// what limits it. ok is false when the channel is not running.
func (s *Service) ChannelPicture(channelID string) (core.ChannelPicture, bool) {
	b := s.broadcasts.running(broadcastKey{channelID: channelID})
	if b == nil || b.providerBacked || b.picture.height <= 0 {
		return core.ChannelPicture{}, false
	}
	height := 0
	b.mu.Lock()
	for _, r := range b.renditions {
		if r.viewers > 0 {
			height = max(height, min(r.height, b.format.Height))
		}
	}
	b.mu.Unlock()
	if height == 0 || height == b.picture.height {
		return core.ChannelPicture{Height: b.picture.height, Limit: b.picture.limit, Reason: b.picture.reason}, true
	}
	return core.ChannelPicture{Height: height, Limit: core.ChannelPictureViewer,
		Reason: fmt.Sprintf("%dp: the devices watching this channel asked for a smaller picture.", height)}, true
}
