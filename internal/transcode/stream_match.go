package transcode

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/langtag"
	"github.com/braedonsaunders/ether/internal/trackmatch"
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
		if typ == "audio" && trackmatch.AudioRole(*s) == langtag.RoleMain {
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

	var best *core.StreamInfo
	bestScore := -1

	for i := range info.Streams {
		s := &info.Streams[i]
		if s.Type != typ || s.External {
			continue
		}
		langRank, incompatible := trackmatch.Compatibility(*prev, *s)
		if incompatible || langRank <= 0 {
			continue
		}

		if typ == "subtitle" {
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
	if trackmatch.AudioRole(*prev) != langtag.RoleMain {
		return nil
	}
	// For main dialogue, fall back only to a main-dialogue default/first track,
	// never to commentary or audio description.
	if defMain != nil {
		return defMain
	}
	return firstMain
}

func isSDHTitle(title string) bool {
	v := strings.ToLower(title)
	return strings.Contains(v, "sdh") || strings.Contains(v, "hearing impaired") || strings.Contains(v, "[cc]") || v == "cc"
}
