package transcode

import (
	"fmt"

	"github.com/braedonsaunders/ether/internal/core"
)

// sourceRates keeps the file estimate separate from the video estimate used
// for a mux that carries only one of the file's audio tracks.
func sourceRates(info core.MediaInfo, v *core.StreamInfo) (file, video int) {
	aggregate := info.BitrateKbps
	if aggregate <= 0 && info.Size > 0 && info.Duration > 0 {
		aggregate = int(float64(info.Size) * 8 / info.Duration.Seconds() / 1000)
	}
	var measured, audio, measuredAudio int
	for i := range info.Streams {
		s := &info.Streams[i]
		measured += max(0, s.BitrateKbps)
		if s.Type == "audio" {
			audio += copiedAudioKbps(s)
			measuredAudio += max(0, s.BitrateKbps)
		}
	}
	file = max(aggregate, measured)
	if aggregate <= 0 {
		file = max(file, measured+audio-measuredAudio)
	}
	if v != nil {
		video = v.BitrateKbps
		if video <= 0 && aggregate > 0 {
			video = aggregate - audio
			if video <= 0 {
				video = aggregate
			}
		}
	}
	return file, video
}

// SourceBitrateKbps estimates original-file delivery, including every track.
func SourceBitrateKbps(info core.MediaInfo) int {
	file, _ := sourceRates(info, info.Video())
	return file
}

type streamRates struct {
	source, sourceVideo int
	video, audio, total int
}

func deliveryRates(info core.MediaInfo, d core.Decision) streamRates {
	v := info.Video()
	a := findStream(info, d.AudioStream, "audio")
	var r streamRates
	r.source, r.sourceVideo = sourceRates(info, v)
	switch {
	case a == nil:
	case d.AudioCopy:
		r.audio = copiedAudioKbps(a)
		// An audio-only file's aggregate is the best estimate for its
		// lone soundtrack when the track has no individual measurement.
		if v == nil && a.BitrateKbps <= 0 && r.source > r.audio {
			tracks := 0
			for _, stream := range info.Streams {
				if stream.Type == "audio" {
					tracks++
				}
			}
			if tracks == 1 {
				r.audio = r.source
			}
		}
	default:
		r.audio = encodedAudioKbps(d, a)
	}
	if v != nil {
		switch {
		case d.VideoCopy:
			r.video = r.sourceVideo
			if r.video <= 0 {
				r.video = bitrateCeiling(v.Height, v.Codec)
			}
		default:
			r.video = encodedVideoKbps(d, r.audio)
		}
	}
	r.total = r.video + r.audio
	if d.Kind == core.DecisionDirectPlay {
		r.total = r.source
	}
	return r
}

func encodedAudioKbps(d core.Decision, a *core.StreamInfo) int {
	kbps := audioBitrateKbps(d.AudioCodec, decisionAudioChannels(d, a))
	if d.AudioBitrateKbps > 0 {
		kbps = min(kbps, d.AudioBitrateKbps)
	}
	return kbps
}

const minRungVideoKbps = 200

func encodedVideoKbps(d core.Decision, audio int) int {
	if d.BitrateKbps <= 0 {
		return max(minRungVideoKbps, bitrateCeiling(d.MaxHeight, d.VideoCodec))
	}
	return max(minRungVideoKbps, d.BitrateKbps-audio)
}

func minimumBitrateReason(kbps int) string {
	return fmt.Sprintf("this stream needs at least %d kbps", kbps)
}
