package plex

import (
	"slices"
	"strings"
	"unicode"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/quality"
	"github.com/braedonsaunders/ether/internal/frontends/plex/model"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/releasepolicy"
)

type bareMKVVersion struct {
	index   int
	variant frontend.ReleaseVariant
}

// Collect before the ordinary label reservation adds an ordinal to a title.
// Clients can also fall back to the container when a Media has no title.
func collectBareMKVVersion(rows []bareMKVVersion, index int, media *model.Media, variant frontend.ReleaseVariant) []bareMKVVersion {
	if variant.MenuEdition != "" {
		return rows
	}
	explicit := false
	for _, attr := range media.Extra {
		label, _ := attr.Value.(string)
		if label == "" || (attr.Name != "title" && attr.Name != "displayTitle") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(label), "MKV") {
			return rows
		}
		explicit = true
	}
	if explicit || media.Container == "mkv" {
		return append(rows, bareMKVVersion{index, variant})
	}
	return rows
}

func distinguishBareMKVVersions(media []model.Media, rows []bareMKVVersion) {
	if len(rows) < 2 {
		return
	}
	facts := make([][5]string, len(rows))
	var differs [5]bool
	for i, row := range rows {
		facts[i] = mkvVersionFacts(row.variant)
		for j, detail := range facts[i] {
			differs[j] = differs[j] || !strings.EqualFold(detail, facts[0][j])
		}
	}
	used := make(map[string]bool, len(media))
	next := 0
	for i, m := range media {
		if next < len(rows) && rows[next].index == i {
			next++
			continue
		}
		for _, attr := range m.Extra {
			if label, ok := attr.Value.(string); ok && (attr.Name == "title" || attr.Name == "displayTitle") {
				used[label] = true
			}
		}
	}
	for i, row := range rows {
		parts := []string{"MKV"}
		for j, detail := range facts[i] {
			if differs[j] && detail != "" {
				parts = append(parts, detail)
			}
		}
		label := quality.DistinctVersionLabel(strings.Join(parts, " · "), used)
		m := &media[row.index]
		m.Extra = slices.DeleteFunc(m.Extra, func(attr model.Attr) bool {
			return attr.Name == "title" || attr.Name == "displayTitle"
		})
		m.Extra = append(m.Extra, model.A("title", label), model.A("displayTitle", label))
	}
}

func mkvVersionFacts(v frontend.ReleaseVariant) [5]string {
	info := v.Release.Info
	name := frontend.VersionReleaseName(v.Release)
	if name != "" {
		parsed := quality.VersionReleaseInfo(name)
		if info.Source == "" {
			info.Source = parsed.Source
		}
		if !info.DolbyVision && !info.HDR10 {
			info.DolbyVision, info.HDR10 = parsed.DolbyVision, parsed.HDR10
		}
		if len(info.Languages) == 0 {
			info.Languages = parsed.Languages
		}
		if info.Group == "" {
			info.Group = parsed.Group
		}
	}
	var dynamicRange string
	switch {
	case info.DolbyVision:
		dynamicRange = "dv"
	case info.HDR10:
		dynamicRange = "hdr10"
		tags := strings.ToUpper(name)
		if strings.Contains(tags, "HDR10+") || strings.Contains(tags, "HDR10PLUS") {
			dynamicRange = "hdr10+"
		}
	}
	languages := info.Languages
	if !v.Info.Estimated {
		if video := v.Info.Video(); video != nil {
			dr := releasepolicy.VideoDynamicRange(video)
			if dr != "sdr" || video.ColorTransfer != "" && video.ColorTransfer != "unknown" && video.ColorTransfer != "unspecified" {
				dynamicRange = dr
			}
		}
		if probed := releasepolicy.ProbedAudioLanguages(v.Info.Streams); len(probed) > 0 {
			languages = probed
		}
	}
	var languageNames []string
	for _, lang := range languages {
		if releaseparse.LanguageCode(lang) != "" {
			languageNames = append(languageNames, releaseparse.LanguageDisplayName(lang))
		}
	}
	slices.Sort(languageNames)
	hdr := map[string]string{"dv": "Dolby Vision", "hdr10": "HDR10", "hdr10+": "HDR10+", "hlg": "HLG"}[dynamicRange]
	return [5]string{
		frontend.SourceLabel(info.Source), hdr, strings.Join(slices.Compact(languageNames), "/"),
		quality.VersionSizeLabel(quality.VersionPayloadSize(v.Release.Size, v.Info)), versionReleaseGroup(v.Release, info.Group),
	}
}

func versionReleaseGroup(release frontend.Release, group string) string {
	group = strings.TrimSpace(group)
	if len(group) > 24 || strings.IndexFunc(group, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '-' && r != '_'
	}) >= 0 {
		return ""
	}
	for _, origin := range []string{release.Indexer, release.IndexerID, release.PlaybackPluginName} {
		if origin = strings.TrimSpace(origin); origin != "" && strings.Contains(strings.ToLower(group), strings.ToLower(origin)) {
			return ""
		}
	}
	return group
}
