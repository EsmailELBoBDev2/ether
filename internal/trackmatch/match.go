// Package trackmatch compares tracks across playback sources.
package trackmatch

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/langtag"
)

// Compatibility returns the language match rank and whether the tracks have
// incompatible types or roles. A zero rank with a compatible role lets callers
// decide whether a fallback in another language is appropriate.
func Compatibility(want, candidate core.StreamInfo) (confidence int, incompatible bool) {
	if want.Type != candidate.Type {
		return 0, true
	}
	switch want.Type {
	case "audio":
		if AudioRole(want) != AudioRole(candidate) {
			return 0, true
		}
	case "subtitle":
		if partialSubtitle(want) != partialSubtitle(candidate) {
			return 0, true
		}
	}
	return streamPairLanguageRank(want, candidate), false
}

// AudioRole identifies main dialogue, commentary, and audio description.
func AudioRole(stream core.StreamInfo) string {
	return langtag.TrackRole(stream.Title, stream.Commentary, stream.VisualImpaired)
}

func partialSubtitle(stream core.StreamInfo) bool {
	return stream.Forced || langtag.ForcedSubtitleTitle(stream.Title)
}

func streamPairLanguageRank(prev, cand core.StreamInfo) int {
	prevLangs := langtag.EffectiveLanguages(prev.Language, prev.Title)
	candLangs := langtag.EffectiveLanguages(cand.Language, cand.Title)

	best := langtag.BestStreamMatchRank(prev.Language, cand.Language, cand.Title)
	for _, pl := range prevLangs {
		if r := langtag.BestStreamMatchRank(pl, cand.Language, cand.Title); r > best {
			best = r
		}
	}
	if best > 0 {
		return best
	}
	// Preserve legacy matching for untagged streams (both empty/undetermined
	// with no language in the title).
	if len(prevLangs) == 0 && len(candLangs) == 0 && strings.EqualFold(strings.TrimSpace(prev.Language), strings.TrimSpace(cand.Language)) {
		return langtag.RankExact
	}
	return 0
}
