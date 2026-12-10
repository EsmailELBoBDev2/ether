package quality

import (
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"strings"
)

// VersionLabel describes the structured facts for a version picker.
func VersionLabel(release core.Release, size int64) string {
	return releaseparse.VersionLabel(release, size)
}

// VersionQualityLabel describes the release’s picture quality and source.
func VersionQualityLabel(release core.Release, media core.MediaInfo) string {
	return releaseparse.VersionQualityLabel(release, media)
}

// VersionLabelFromMedia describes a version from a plan or probed copy.
func VersionLabelFromMedia(release core.Release, media core.MediaInfo) string {
	return releaseparse.VersionLabelFromMedia(release, media)
}

// VersionReleaseInfo supplies parsed facts when a plan only has a release name.
func VersionReleaseInfo(name string) core.ReleaseInfo {
	return releaseparse.Parse(name)
}

func DiscSourceLabel(release core.Release, format string) string {
	return releaseparse.DiscSourceLabel(release, format)
}

func VersionEditionLabel(edition string) string      { return releaseparse.VersionEditionLabel(edition) }
func VersionAudioLabel(info core.ReleaseInfo) string { return core.VersionAudioLabel(info) }

// VersionLanguageLabel lists the audio language codes a release declares
// ("ENG/JPN"), or "" when it declares none reliably.
func VersionLanguageLabel(info core.ReleaseInfo) string {
	return releaseparse.LanguageCodesLabel(info.Languages)
}
func VersionSizeLabel(size int64) string { return core.VersionSizeLabel(size) }
func DistinctVersionLabel(label string, used map[string]bool) string {
	return core.DistinctVersionLabel(label, used)
}

// StereoLayout reports the layout from cached media or the release metadata.
func StereoLayout(release core.Release, media core.MediaInfo) string {
	return releaseparse.StereoLayout(release, "", media)
}

// WithStereoLabel includes the detected layout in a version label.
func WithStereoLabel(label, layout string) string {
	return releaseparse.WithStereoLabel(label, layout)
}

// VariantLabel is the shared picker label. Configured slots and resolver
// offers already have labels, including labels for sources not yet found.
func VariantLabel(v core.ReleaseVariant) string {
	if v.Label == "" && (v.Release.Info.Height > 0 || !v.Info.Estimated && v.Info.Video() != nil) {
		media := v.Info
		if media.Estimated {
			media.Size = 0
			media.Streams = nil
		}
		v.Label = VersionLabelFromMedia(v.Release, media)
	}
	return WithStereoLabel(v.Label, StereoLayout(v.Release, v.Info))
}

// VariantDisplay keeps known source facts separate from playback estimates.
func VariantDisplay(v core.ReleaseVariant, movie bool) frontend.VersionDisplay {
	out := frontend.VersionDisplay{Label: VariantLabel(v)}
	r := v.Release
	if r.ID == "" || strings.HasPrefix(r.ID, frontend.VersionSelectorPrefix) {
		return out
	}
	out.ReleaseName = frontend.VersionReleaseName(r)
	out.Height = r.Info.Height
	out.AudioCodec = r.Info.AudioCodec
	out.HDR = r.Info.HDR10 || r.Info.DolbyVision
	switch {
	case v.Info.FileSize > 0:
		out.Size = v.Info.FileSize
	case !v.Info.Estimated && v.Info.Size > 0:
		out.Size = v.Info.Size
	case movie && r.Size > 0 && r.KnownFileCount() <= 1 && !r.Info.FullSeason && (r.Target == nil || r.Target.PackID == ""):
		out.Size = r.Size
	}
	return out
}
