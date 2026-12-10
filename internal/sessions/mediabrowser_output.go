package sessions

import (
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/transcode"
)

// A complete target remains authoritative. An empty or partial target can
// still tell us which transport the player knows how to open.
func mediaBrowserFallbackTarget(caps core.ClientCaps, info core.MediaInfo, delivery string) bool {
	if (caps.Protocol != "jellyfin" && caps.Protocol != "emby") || info.Video() == nil {
		return false
	}
	hasTransport, matchesTransport := false, false
	if p := caps.Profiles; p != nil {
		for _, target := range p.Transcoding {
			if target.MediaType != "" && !strings.EqualFold(target.MediaType, "video") {
				continue
			}
			switch target.Delivery {
			case "hls", "dash", "http":
				hasTransport = true
				matchesTransport = matchesTransport || target.Delivery == delivery
			}
			if target.Delivery != "" && len(target.Containers) > 0 && len(target.VideoCodecs) > 0 &&
				(profileStream(info, "audio", -1) == nil || len(target.AudioCodecs) > 0) {
				return false
			}
		}
	}
	return !hasTransport || matchesTransport
}

func (b *Broker) mediaBrowserFallback(ps *core.PlaySession, caps core.ClientCaps, opts core.DecideOptions, allow *bool, delivery string) (core.Decision, bool) {
	if b.deps.Transcoder == nil || !mediaBrowserFallbackTarget(caps, ps.Info, delivery) {
		return core.Decision{}, false
	}
	opts.DirectPlay = false
	caps.NoVideoTranscode = b.videoOff(caps)
	caps.TranscodeVideoCodecs = []string{"h264"}
	caps.TranscodeAudioCodecs = []string{"aac"}
	// Registry defaults may include surround codecs for the app family.
	// Require a device profile to advertise AC-3 before using it here.
	if p := caps.Profiles; p != nil && !caps.ConvertSurroundAudio {
		declaredAC3 := slices.ContainsFunc(p.DirectPlay, func(profile core.ClientDirectPlayProfile) bool {
			return slices.Contains(profile.AudioCodecs, "ac3")
		}) || slices.ContainsFunc(p.Transcoding, func(profile core.ClientTranscodeProfile) bool {
			return slices.Contains(profile.AudioCodecs, "ac3")
		})
		if declaredAC3 {
			caps.TranscodeAudioCodecs = append(caps.TranscodeAudioCodecs, "ac3")
		}
	}
	caps.AudioLimits = append(slices.Clone(caps.AudioLimits), core.AudioLimit{Codec: "aac", Name: "audio.channels", Type: "upperBound", Value: 2})
	if delivery == "http" {
		opts.Protocol, opts.HTTPContainer = core.ProtocolHTTP, transcode.ContainerFMP4
	} else {
		opts.Protocol = core.ProtocolHLS
		caps.HLSContainers = []string{transcode.ContainerMPEGTS, transcode.ContainerFMP4}
	}
	d := b.deps.Transcoder.Decide(ps.Info, caps, opts)
	if d.Kind == "" || d.Kind == core.DecisionDirectPlay || d.VideoCodec != "h264" ||
		(d.AudioCodec != "" && !slices.Contains(caps.TranscodeAudioCodecs, d.AudioCodec)) ||
		(d.Container != transcode.ContainerFMP4 && (delivery != "hls" || d.Container != transcode.ContainerMPEGTS)) ||
		(caps.NoVideoTranscode && decisionEncodesVideo(d, ps.Info)) ||
		(allow != nil && !*allow && decisionEncodes(d, ps.Info)) ||
		(d.Kind == core.DecisionRemux && !opts.DirectStream) {
		return d, false
	}
	return constrainedH264(d, ps.Info, caps, b.h264EncoderVerified())
}
