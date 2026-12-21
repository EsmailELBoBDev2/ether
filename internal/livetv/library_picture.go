package livetv

import (
	"fmt"
	"slices"
	"sync"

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

// libraryUpgradesReady offers pictures better than the baseline. The picture is
// chosen once, when a channel starts, and stays until it stops.
const libraryUpgradesReady = true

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
	hardware     bool // the baseline's host class, sampled once when the channel starts
	height, kbps int
	upgraded     bool // better than the baseline
	// grant is what the better picture holds for as long as its channel runs:
	// processor time, and one encoder slot shared with the baseline's full
	// rendition, whose viewers it takes over.
	grant  *transcode.ChannelGrant
	limit  core.ChannelPictureLimit
	reason string
}

// rendition is one viewer's rendition of a channel showing p: the upgrade when
// their limits allow all of it, their baseline rendition otherwise.
func (p libraryPicture) rendition(caps core.ClientCaps) (height, kbps int) {
	height, kbps = baselineRendition(p.hardware, caps)
	fullHeight, fullKbps := baselineFull(p.hardware)
	if p.upgraded && height == fullHeight && kbps == fullKbps &&
		(caps.MaxHeight <= 0 || caps.MaxHeight >= p.height) &&
		(caps.MaxBitrateKbps <= 0 || caps.MaxBitrateKbps >= p.kbps) {
		return p.height, p.kbps
	}
	return min(height, p.height), kbps
}

// sharesSlot reports a rendition for viewers without a lower limit. The better
// picture and the baseline's are one encoder's worth of viewers.
func (p libraryPicture) sharesSlot(height, kbps int) bool {
	fullHeight, fullKbps := baselineFull(p.hardware)
	return height == p.height && kbps == p.kbps || height == fullHeight && kbps == fullKbps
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

// Why a channel's picture is what it is, as the owner reads it beside the
// height and bitrate. Nothing here claims a speed that was not measured.
const (
	pictureOnProcessor    = "Playing on the processor."
	pictureNoGraphics     = "Playing on the processor. No graphics card was found."
	pictureNoVideoEncoder = "The graphics card can't make this kind of video, so the processor does it."
	pictureStartedBusy    = "The server was busy when this channel started."
	pictureOtherChannels  = "Other channels are using the processor right now."
)

// pictureReason is the sentence for a limit. height is the best ready copy's
// for ChannelPictureSource, and the picture to return to for ChannelPictureBusy.
func pictureReason(limit core.ChannelPictureLimit, height int) string {
	switch limit {
	case core.ChannelPictureUnlimited:
		return "This server can handle 4K channels."
	case core.ChannelPictureProcessor:
		return "This server's processor isn't fast enough for 4K channels."
	case core.ChannelPictureGraphics:
		return "This server's graphics card isn't fast enough for 4K channels."
	case core.ChannelPictureUntested:
		return "Ether hasn't checked yet whether this server can handle 4K."
	case core.ChannelPictureMemory:
		return "The server doesn't have enough free memory for 4K."
	case core.ChannelPictureSource:
		return fmt.Sprintf("The best copy available is %dp.", height)
	case core.ChannelPictureViewer:
		return "Everyone watching is on a smaller picture."
	case core.ChannelPictureBusy:
		return fmt.Sprintf("The server is busy. The picture goes back to %dp when it can keep up.", height)
	case core.ChannelPictureNextStart:
		return "4K starts the next time this channel does."
	}
	return ""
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
	hw := core.HWAccel{}
	if tc := s.transcoder(); tc != nil {
		hw = tc.HWAccel()
	}
	if hw.Name != "" && hw.Name != "none" {
		p := libraryPicture{hardware: true, height: 1080, kbps: baselineHardwareKbps, limit: core.ChannelPictureUntested, reason: pictureReason(core.ChannelPictureUntested, 0)}
		if !slices.Contains(hw.Encoders, "h264_"+hw.Name) {
			p.limit, p.reason = core.ChannelPictureProcessor, pictureNoVideoEncoder
			return p
		}
		if upgrades && s.reserveLibraryPicture(&p) {
			p.kbps, p.upgraded = steadyBitrateFloor(1080), true
		}
		return p
	}
	p := libraryPicture{height: 720, kbps: baselineSoftwareKbps, limit: core.ChannelPictureProcessor, reason: pictureOnProcessor}
	if source, ok := s.transcoder().(interface{ NoGraphicsFound() bool }); ok && source.NoGraphicsFound() {
		p.reason = pictureNoGraphics
	}
	capacity, ok := s.transcoder().(interface {
		ContinuousBudget() (cores float64, hardware bool)
		ContinuousBudgetKnown() bool
	})
	if !upgrades || !ok || !capacity.ContinuousBudgetKnown() {
		return p
	}
	if s.broadcasts.steadyStrained() {
		p.reason = pictureStartedBusy
		return p
	}
	budget, _ := capacity.ContinuousBudget()
	load := s.broadcasts.libraryLoad()
	switch {
	// Leave room for one more channel: a running picture is not taken back.
	case load+librarySoftwareCost(1080)+librarySoftwareCost(720) <= budget && s.reserveLibraryPicture(&p):
		p.height, p.kbps, p.upgraded = 1080, steadyBitrateFloor(1080), true
		p.limit, p.reason = core.ChannelPictureUntested, pictureReason(core.ChannelPictureUntested, 0)
	case load+librarySoftwareCost(720) <= budget:
		p.kbps, p.upgraded = steadyBitrateFloor(720), true
		if load > 0 && librarySoftwareCost(1080)+librarySoftwareCost(720) <= budget {
			p.reason = pictureOtherChannels
		}
	}
	return p
}

// reserveLibraryPicture reserves a better 1080p picture in one step, against
// every running channel and on-demand encode.
func (s *Service) reserveLibraryPicture(p *libraryPicture) bool {
	source, ok := s.transcoder().(interface {
		ReserveChannelWork(transcode.ChannelWork) (*transcode.ChannelGrant, error)
	})
	if !ok {
		return false
	}
	grant, err := source.ReserveChannelWork(transcode.ChannelWork{Kind: transcode.ChannelWorkOptional, Codec: "h264", Height: 1080, WorkingHeight: 1080, FPSNum: 30, FPSDen: 1})
	if err != nil {
		return false
	}
	grant.ShareSlot()
	p.grant = grant
	return true
}

// baseline is the picture the same host shows without an upgrade.
func (p libraryPicture) baseline() libraryPicture {
	p.height, p.kbps = baselineFull(p.hardware)
	p.upgraded, p.grant = false, nil
	p.limit, p.reason = core.ChannelPictureProcessor, pictureStartedBusy
	return p
}

func (s *Service) libraryFormat(p libraryPicture) transcode.RawFormat {
	return transcode.RawFormat{Width: p.height * 16 / 9, Height: p.height, FPSNum: 30, FPSDen: 1, SampleRate: 48000, Channels: 2, PixelFormat: s.broadcastPixelFormat()}
}

// lockLibraryStart serialises starting one output, so viewers who tune a cold
// channel together all get the picture that was reserved for it.
func (s *Service) lockLibraryStart(key broadcastKey) func() {
	s.libraryStartMu.Lock()
	if s.libraryStarts == nil {
		s.libraryStarts = map[broadcastKey]*libraryStart{}
	}
	start := s.libraryStarts[key]
	if start == nil {
		start = &libraryStart{}
		s.libraryStarts[key] = start
	}
	start.waiting++
	s.libraryStartMu.Unlock()
	start.mu.Lock()
	return func() {
		start.mu.Unlock()
		s.libraryStartMu.Lock()
		if start.waiting--; start.waiting == 0 {
			delete(s.libraryStarts, key)
		}
		s.libraryStartMu.Unlock()
	}
}

type libraryStart struct {
	mu      sync.Mutex
	waiting int
}

// libraryPictureFor is the picture of the running output for key, or of a new
// one. A new picture's reservation belongs to the caller; a running one's stays
// with its output.
func (s *Service) libraryPictureFor(key broadcastKey) (libraryPicture, transcode.RawFormat) {
	if running := s.broadcasts.running(key); running != nil && running.picture.height > 0 {
		p := running.picture
		p.grant = nil
		return p, running.format
	}
	p := s.newLibraryPicture(libraryUpgradesReady)
	return p, s.libraryFormat(p)
}

// ChannelPicture reports the best picture a running library channel sends and
// what limits it, across its shared, personal and recovery outputs. ok is false
// when no rendition is being watched.
func (s *Service) ChannelPicture(channelID string) (core.ChannelPicture, bool) {
	var best core.ChannelPicture
	for _, b := range s.broadcasts.channelOutputs(channelID) {
		if b.providerBacked || b.picture.height <= 0 {
			continue
		}
		p := b.sentPicture()
		if p.Height > 0 && (p.Height > best.Height || p.Height == best.Height && p.BitrateKbps > best.BitrateKbps) {
			best = p
		}
	}
	return best, best.Height > 0
}

// channelOutputs lists a channel's running outputs under every key.
func (r *broadcastRegistry) channelOutputs(channelID string) []*broadcast {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*broadcast
	for key, b := range r.outputs {
		if key.channelID != channelID || b == nil {
			continue
		}
		b.mu.Lock()
		if !b.closed && (b.ctx == nil || b.ctx.Err() == nil) {
			out = append(out, b)
		}
		b.mu.Unlock()
	}
	return out
}

// sentPicture is the best rendition someone is watching. Its height comes from
// the published media, which an enhanced rendition can change.
func (b *broadcast) sentPicture() core.ChannelPicture {
	b.mu.Lock()
	var watched []*broadcastRendition
	for _, r := range b.renditions {
		if r.viewers > 0 {
			watched = append(watched, r)
		}
	}
	b.mu.Unlock()
	sent := core.ChannelPicture{Limit: b.picture.limit, Reason: b.picture.reason}
	for _, r := range watched {
		index := r.encoder.Segments()
		if index == nil {
			continue
		}
		_, _, height, _ := index.Format()
		if height <= 0 {
			height = min(r.height, b.format.Height)
		}
		kbps := 0
		if published, ok := index.(interface{ PublishedKbps() int }); ok {
			kbps = published.PublishedKbps()
		}
		if height > sent.Height || height == sent.Height && kbps > sent.BitrateKbps {
			sent.Height, sent.BitrateKbps = height, kbps
		}
	}
	if sent.Height > 0 && sent.Height < b.picture.height {
		sent.Limit, sent.Reason = core.ChannelPictureViewer, pictureReason(core.ChannelPictureViewer, 0)
	}
	return sent
}
