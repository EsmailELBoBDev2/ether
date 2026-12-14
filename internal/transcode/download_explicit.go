package transcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

var ErrDownloadPreempted = errors.New("download encoder yielded to playback")

func (d *DownloadRemuxer) ExplicitAvailable() bool {
	return !d.m.videoTranscodingOffFor(d.m.hardware())
}

// ExplicitVariants uses the playback quality menu with the device's offline
// decoders and the MP4 muxer's supported output families.
func (d *DownloadRemuxer) ExplicitVariants(info core.MediaInfo, caps core.ClientCaps, offline interface {
	Valid() bool
	SupportsVideo(core.MediaInfo) bool
	SupportsAudio(string) bool
}) []core.QualityVariant {
	if !d.ExplicitAvailable() || caps.NoVideoTranscode || !offline.Valid() || info.Estimated || info.Video() == nil {
		return nil
	}
	caps.VideoCodecs = nil
	for _, codec := range []string{"h264", "hevc"} {
		if offline.SupportsVideo(core.MediaInfo{Container: "mp4", Streams: []core.StreamInfo{{Type: "video", Codec: codec}}}) {
			caps.VideoCodecs = append(caps.VideoCodecs, codec)
		}
	}
	hw := d.m.hardware()
	base := core.Decision{AudioStream: -1, SubtitleStream: -1}
	if audio := pickAudio(info, -1); audio != nil {
		for _, codec := range []string{"aac", "ac3"} {
			if offline.SupportsAudio(codec) {
				base.AudioCodec = codec
				break
			}
		}
		if base.AudioCodec == "" {
			return nil
		}
		base.AudioStream = audio.Index
		base.AudioChannels = min(2, max(1, audio.Channels))
		base.AudioSampleRate = 48000
		base.AudioBitrateKbps = 192
	}
	variants, _ := VelaQualityVariants(info, base, caps, 0, caps.MaxHeight, caps.MaxBitrateKbps, qualitySupportFor(hw))
	variants = slices.DeleteFunc(variants, func(q core.QualityVariant) bool {
		spec := runSpec{Info: info, Decision: q.Decision, Accel: hw.hw, Features: hw.feat}
		enc, _ := spec.videoEncoder()
		return q.Rung.Codec == "hevc" && enc == "libx264"
	})
	slices.SortStableFunc(variants, func(a, b core.QualityVariant) int {
		score := func(q core.QualityVariant) int {
			if q.Rung.Codec == "h264" && (q.Decision.AudioCodec == "aac" || q.Decision.AudioCodec == "") {
				return 0
			}
			return 1
		}
		return score(a) - score(b)
	})
	return variants
}

// ExplicitDownload writes exactly the selected quality to a preallocated
// staging location. Existing remux callers retain their source fallback.
func (d *DownloadRemuxer) ExplicitDownload(ctx context.Context, req core.DownloadRemuxRequest, q core.QualityVariant, path string, maxBytes int64, progress func(float64)) (*core.MediaInfo, error) {
	if !d.ExplicitAvailable() || req.Caps.NoVideoTranscode {
		return nil, ErrVideoTranscodingDisabled
	}
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release, err := d.acquireViewerEncode(ctx, req.ViewerID)
	if err != nil {
		return nil, err
	}
	defer release()

	jobCtx, slot, err := d.m.AcquireTranscodeSlot(ctx, SlotBackground)
	if err != nil {
		return nil, err
	}
	defer slot()
	hw := d.m.hardware()
	decision := q.Decision
	decision.Container = ContainerFMP4
	spec := runSpec{Input: req.InputURL, Info: req.Info, Decision: decision, Accel: hw.hw, Features: hw.feat}
	run := func(softwareDecode bool) error {
		spec.SoftwareDecode = softwareDecode
		args := downloadConvertArgs(spec, path)
		for n := 0; n+1 < len(args); n++ {
			if args[n] == "-map_chapters" {
				args[n+1] = "0"
			}
		}
		for _, sub := range req.Info.Streams {
			if sub.Type == "subtitle" && !sub.External && IsTextSubtitle(sub.Codec) {
				args = downloadTextArgs(args, req.Info, sub.Index, path)
				break
			}
		}
		// Allow room in the reservation for the last muxed packets and moov.
		args = append(args[:len(args)-1], "-fs", strconv.FormatInt(maxBytes-(1<<20), 10), path)
		cmd := Command{Path: hw.ffmpeg, Args: args, Stderr: io.Discard, hardwareDevice: hw.hw.Device, hardwareLoad: spec.hardwareLoad()}
		if progress != nil && req.Info.Duration > 0 {
			cmd.Stdout = &progressWriter{dur: req.Info.Duration, fn: progress}
		}
		return d.runDownloadWatched(jobCtx, cmd)
	}
	err = run(false)
	if errors.Is(err, errVAAPIUHDDecodeBusy) {
		err = run(true)
	}
	if jobCtx.Err() != nil && ctx.Err() == nil {
		return nil, ErrDownloadPreempted
	}
	if err != nil {
		return nil, err
	}
	out, err := d.m.Probe(ctx, path)
	if err != nil {
		return nil, err
	}
	v, a := out.Video(), pickAudio(*out, -1)
	if v == nil || v.Codec != q.Rung.Codec || v.Width != q.Rung.Width || v.Height != q.Rung.Height ||
		encodedRange(v) != q.Rung.DynamicRange || (decision.AudioCodec != "" && (a == nil || a.Codec != decision.AudioCodec)) {
		return nil, fmt.Errorf("download: finished file does not match selected quality")
	}
	if out.Duration <= 0 || req.Info.Duration > 0 && out.Duration+max(time.Second, req.Info.Duration/1000) < req.Info.Duration {
		return nil, core.ErrDownloadBudget
	}
	return out, nil
}
