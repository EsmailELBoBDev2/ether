package transcode

import (
	"fmt"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

func decisionAudioChannels(d core.Decision, src *core.StreamInfo) int {
	if d.AudioChannels > 0 {
		return d.AudioChannels
	}
	return outputChannels(d.AudioCodec, src)
}

// OutputAudioChannels returns the encoder's channel count for the selected input.
func OutputAudioChannels(d core.Decision, src *core.StreamInfo) int {
	return decisionAudioChannels(d, src)
}

func decisionAudioRate(d core.Decision) int {
	if d.AudioSampleRate > 0 {
		return d.AudioSampleRate
	}
	return 48000
}

// preserveAudio keeps the configuration held by an existing decoder. Equal
// codec names do not make AAC packets interchangeable: channel layout and
// sample rate also live in the MP4 AudioSpecificConfig. Re-encode a changed
// input to the output already accepted by the client.
func preserveAudio(d core.Decision, old, next *core.StreamInfo) (core.Decision, string) {
	if old == nil || next == nil {
		return d, ""
	}
	codec := d.AudioCodec
	channels, rate := decisionAudioChannels(d, old), decisionAudioRate(d)
	if d.AudioCopy {
		codec = old.Codec
		if old.Channels > 0 {
			channels = old.Channels
		}
		if old.SampleRate > 0 {
			rate = old.SampleRate
		}
	}
	d.AudioChannels, d.AudioSampleRate = channels, rate
	if d.AudioCopy && (next.Codec != codec || next.Channels != channels || next.SampleRate != rate) {
		d.AudioCopy, d.AudioCodec = false, codec
		return d, fmt.Sprintf("audio %s %dch/%dHz re-encoded to %s %dch/%dHz", next.Codec, next.Channels, next.SampleRate, codec, channels, rate)
	}
	return d, ""
}

// A copied track can have a rate the corresponding encoder cannot produce.
// Only force rates supported by the encoder; the collector checks the actual
// muxed clock, including codecs with a fixed MP4 timebase.
func canEncodeAudioRate(codec string, rate int) bool {
	switch codec {
	case "", "aac":
		return slices.Contains([]int{7350, 8000, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000}, rate)
	case "ac3", "eac3":
		return rate == 32000 || rate == 44100 || rate == 48000
	case "opus":
		return rate == 48000
	case "mp3":
		return slices.Contains([]int{8000, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000}, rate)
	case "flac":
		return rate > 0 && rate <= 655350
	default:
		return rate > 0 && strings.HasPrefix(codec, "pcm")
	}
}
