package releasepolicy

import (
	"regexp"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

var channelDisc = regexp.MustCompile(`(?i)(?:^|[ ._/\[\]()-])(?:ISO|BDISO|DVDISO|BDMV|BD25|BD50|BD66|BD100|DVD5|DVD9|(?:COMPLETE|FULL)[ ._-]*(?:BLURAY|BLU-RAY|UHD)|DISC[ ._-]*IMAGE)(?:$|[ ._/\[\]()-])`)

// ChannelSourceMaxHeight is the ordinary source ceiling for scheduled channels.
const ChannelSourceMaxHeight = 1080

// ChannelSourceAllowed is the owner's hard source envelope for virtual TV.
// Network headroom never admits 4K, remuxes or disc images. Ordinary encodes
// reserve 25% of the rendition budget for variable bitrate and cheap playout.
// Unknown individual file size is checked again after opening a pack/link.
func ChannelSourceAllowed(r core.Release, duration time.Duration, renditionKbps int) bool {
	if renditionKbps <= 0 {
		return true
	}
	parsed := releaseparse.Parse(r.Name)
	if r.Info.Height > ChannelSourceMaxHeight || parsed.Height > ChannelSourceMaxHeight ||
		r.Info.Source == core.SourceRemux || parsed.Source == core.SourceRemux ||
		!channelPictureSource(r, "", core.MediaInfo{}) {
		return false
	}
	if r.Size <= 0 {
		return true
	}
	return duration > 0 && float64(r.Size)*8/duration.Seconds() <= float64(renditionKbps)*1000*.75
}

func channelPictureSource(r core.Release, name string, info core.MediaInfo) bool {
	for _, container := range []string{r.Info.Container, info.Container} {
		if strings.EqualFold(container, "iso") || strings.EqualFold(container, "bdmv") {
			return false
		}
	}
	return !channelDisc.MatchString(r.Name) && !channelDisc.MatchString(name) &&
		!releaseparse.IsStereo(releaseparse.StereoLayout(r, name, info))
}

// ChannelUpgradeHeight keeps the 4K and HDR envelope behind one readiness
// decision from the pipeline. It never changes the ordinary channel envelope.
func ChannelUpgradeHeight(up core.ChannelSourceUpgrade) int {
	if up.HDR && up.MaxHeight >= 2160 {
		return 2160
	}
	return min(up.MaxHeight, ChannelSourceMaxHeight)
}

// ChannelUpgradeListingAllowed only qualifies a candidate for a trial.
func ChannelUpgradeListingAllowed(r core.Release, up core.ChannelSourceUpgrade) bool {
	limit := ChannelUpgradeHeight(up)
	parsed := releaseparse.Parse(r.Name)
	return limit > 0 && max(r.Info.Height, parsed.Height) <= limit &&
		channelPictureSource(r, "", core.MediaInfo{}) &&
		(limit == 2160 || !(r.Info.HDR10 || r.Info.DolbyVision || parsed.HDR10 || parsed.DolbyVision))
}

// ChannelUpgradeMediaAllowed requires exact-file probe facts, even when the
// listing claims this is an SDR encode. Unknown transfer characteristics
// cannot establish SDR for an upgrade.
func ChannelUpgradeMediaAllowed(r core.Release, name string, info core.MediaInfo, up core.ChannelSourceUpgrade) bool {
	if !ChannelUpgradeListingAllowed(r, up) || !channelPictureSource(r, name, info) ||
		info.Estimated || info.DurationEstimated || info.Duration <= 0 {
		return false
	}
	limit := ChannelUpgradeHeight(up)
	v := info.Video()
	if v == nil || v.Codec == "" || v.BitDepth <= 0 || v.Width <= 0 || v.Height <= 0 ||
		v.Width > limit*16/9 || v.Height > limit || v.MalformedHEVC {
		return false
	}
	switch v.ColorTransfer {
	case "bt709", "gamma22", "gamma28", "smpte170m", "smpte240m", "iec61966-2-1", "bt2020-10", "bt2020-12":
		return limit == 2160 || !(v.DolbyVision || (v.HDR10Plus != nil && *v.HDR10Plus))
	case "smpte2084", "arib-std-b67":
		return limit == 2160
	default:
		return false
	}
}
