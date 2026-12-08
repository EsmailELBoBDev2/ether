package transcode

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/langtag"
)

// matchReplacementStream finds the stream in info that best matches prev across
// release failovers and version switches:
//   - Protects main dialogue audio from accidentally swapping onto commentary
//     or audio-description tracks that share the same language tag (and fails
//     closed to nil when the replacement release contains only commentary/AD
//     audio tracks).
//   - Preserves intentionally selected commentary or audio-description roles,
//     failing closed to nil when the replacement release lacks a track with
//     that role so an intentional special role is never silently lost.
//   - Evaluates extended BCP-47 language rank (including stream title language
//     inference for "und"/"mul"/blank tags and regional/script refinements).
//   - Breaks audio ties by codec compatibility, channel-count proximity,
//     channel layout, and default disposition.
//   - Never invents subtitles the viewer did not pick, and keeps
//     full dialogue and partial subtitle choices distinct.
func matchReplacementStream(info core.MediaInfo, prev *core.StreamInfo, typ string) *core.StreamInfo {
	var first, def, firstMain, defMain *core.StreamInfo
	for i := range info.Streams {
		s := &info.Streams[i]
		if s.Type != typ || s.External {
			continue
		}
		if first == nil {
			first = s
		}
		if s.Default && def == nil {
			def = s
		}
		if typ == "audio" && streamRole(s) == langtag.RoleMain {
			if firstMain == nil {
				firstMain = s
			}
			if s.Default && defMain == nil {
				defMain = s
			}
		}
	}

	if prev == nil {
		if typ == "subtitle" {
			return nil
		}
		if defMain != nil {
			return defMain
		}
		if firstMain != nil {
			return firstMain
		}
		if def != nil {
			return def
		}
		return first
	}

	prevRole := streamRole(prev)
	var best *core.StreamInfo
	bestScore := -1

	for i := range info.Streams {
		s := &info.Streams[i]
		if s.Type != typ || s.External {
			continue
		}
		langRank := streamPairLanguageRank(prev, s)
		if langRank <= 0 {
			continue
		}

		if typ == "subtitle" {
			if (prev.Forced || langtag.ForcedSubtitleTitle(prev.Title)) != (s.Forced || langtag.ForcedSubtitleTitle(s.Title)) {
				continue
			}
			score := langRank * 1000
			if prev.Title != "" && strings.EqualFold(strings.TrimSpace(prev.Title), strings.TrimSpace(s.Title)) {
				score += 100
			}
			if s.Codec == prev.Codec {
				score += 200
			}
			if isSDHTitle(s.Title) == isSDHTitle(prev.Title) {
				score += 50
			}
			if s.Default {
				score += 5
			}
			if score > bestScore {
				best, bestScore = s, score
			}
			continue
		}

		candRole := streamRole(s)
		if candRole != prevRole {
			// Never swap main dialogue onto commentary/AD, and never silently
			// replace an intentionally selected commentary or AD role with a
			// different role.
			continue
		}

		score := 10000 + langRank*1000
		if s.Codec == prev.Codec && s.Forced == prev.Forced {
			score += 250
		}
		if prev.Channels > 0 && s.Channels > 0 {
			diff := s.Channels - prev.Channels
			if diff < 0 {
				diff = -diff
			}
			score += max(0, 10-diff) * 20
		}
		if prev.ChannelLayout != "" && s.ChannelLayout == prev.ChannelLayout {
			score += 25
		}
		if s.Default {
			score += 5
		}
		if score > bestScore {
			best, bestScore = s, score
		}
	}

	if best != nil {
		return best
	}
	if typ == "subtitle" {
		return nil // never invent subtitles the user did not pick
	}
	// If the viewer intentionally selected a special role (commentary or audio
	// description) and no compatible track in that role exists in the replacement
	// release, fail closed rather than silently losing the selected role.
	if prevRole != langtag.RoleMain {
		return nil
	}
	// For main dialogue, fall back only to a main-dialogue default/first track,
	// never to commentary or audio description.
	if defMain != nil {
		return defMain
	}
	return firstMain
}

func streamRole(s *core.StreamInfo) string {
	if s == nil {
		return langtag.RoleMain
	}
	return langtag.TrackRole(s.Title, s.Commentary, s.VisualImpaired)
}

func streamPairLanguageRank(prev, cand *core.StreamInfo) int {
	if prev == nil || cand == nil {
		return 0
	}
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

func isSDHTitle(title string) bool {
	v := strings.ToLower(title)
	return strings.Contains(v, "sdh") || strings.Contains(v, "hearing impaired") || strings.Contains(v, "[cc]") || v == "cc"
}
