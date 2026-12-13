package ratings

import (
	"math"
	"strconv"

	"github.com/braedonsaunders/ether/internal/core"
)

// Presented is the wire-neutral form of one title's cached provider ratings.
// Community is 0–10 and Critic is 0–100, matching the Jellyfin and Emby
// fields Android TV divides by 10 and 100. A nil pointer means that configured
// source had no cached value. Sources lists every cached badge, including
// Letterboxd, under its own name.
type Presented struct {
	Community *float64
	Critic    *float64
	Sources   []PresentedSource
}

// PresentedSource is one named score. Score is 0–100. Display is the
// source scale the viewer reads.
type PresentedSource struct {
	Source, Name, Display string
	Score                 float64
	Votes                 int64
}

type scoreSource struct {
	wire, name, format string
	scale              float64
}

var scoreSources = map[string]scoreSource{
	"imdb":       {"imdb", "IMDb", "decimal", 10},
	"tomatoes":   {"rt_critic", "RT", "percent", 100},
	"popcorn":    {"rt_audience", "RT Audience", "percent", 100},
	"metacritic": {"metacritic", "Metacritic", "", 100},
	"letterboxd": {"letterboxd", "Letterboxd", "decimal", 5},
	"tmdb":       {"tmdb", "TMDB", "", 100},
	"trakt":      {"trakt", "Trakt", "", 100},
}

func canonicalSource(source string) string {
	switch source {
	case "letterbox":
		return "letterboxd"
	case "tomatoesaudience":
		return "popcorn"
	default:
		return source
	}
}

func (b Badge) Valid() bool {
	return b.Scale > 0 && !math.IsInf(b.Scale, 0) && valid(b.Value, b.Scale)
}

// CanonicalBadges also handles rows written before aliases were deduplicated.
// A canonical spelling wins over an alias. For equal spellings priority goes
// to more votes, with the first valid score kept on ties.
func CanonicalBadges(badges []Badge) []Badge {
	var out []Badge
	indices := make(map[string]int, len(scoreSources))
	exact := make(map[string]bool, len(scoreSources))
	for _, b := range badges {
		source := canonicalSource(b.Source)
		if _, ok := scoreSources[source]; !ok || !b.Valid() {
			continue
		}
		isExact := b.Source == source
		b.Source = source
		if i, ok := indices[source]; ok {
			if (isExact && !exact[source]) || (isExact == exact[source] && b.Votes > out[i].Votes) {
				out[i] = b
				exact[source] = isExact
			}
			continue
		}
		indices[source] = len(out)
		exact[source] = isExact
		out = append(out, b)
	}
	return out
}

// CatalogueBadge returns an eligible catalogue score, including a voted zero.
func CatalogueBadge(t *core.Title) *Badge {
	b := Badge{Source: "tmdb", Value: t.Rating, Scale: 10, Votes: int64(t.VoteCount)}
	if b.Votes <= 0 || !b.Valid() {
		return nil
	}
	return &b
}

type SlotReason uint8

const (
	SlotDisabled SlotReason = iota
	SlotDefault
	SlotSelected
	SlotMissing
	SlotFallback
)

// ResolveSlot resolves one rating preference using the scores available to
// the caller. The reason lets clients preserve a pre-existing default score.
func ResolveSlot(source, missing string, badges []Badge, catalogue *Badge) (*Badge, SlotReason) {
	switch source {
	case "none":
		return nil, SlotDisabled
	case "":
		return catalogue, SlotDefault
	}
	source = canonicalSource(source)
	for _, b := range badges {
		if b.Source == source && b.Valid() {
			return &b, SlotSelected
		}
	}
	if missing != "none" && catalogue != nil {
		return catalogue, SlotFallback
	}
	return nil, SlotMissing
}

// Present maps cached provider scores through the owner's choices.
func Present(cfg Settings, badges []Badge) Presented {
	return present(cfg, badges, nil)
}

// PresentTitle also resolves defaults and fallbacks from the catalogue.
func PresentTitle(cfg Settings, badges []Badge, title *core.Title) Presented {
	return present(cfg, badges, CatalogueBadge(title))
}

func present(cfg Settings, badges []Badge, catalogue *Badge) Presented {
	var out Presented
	if !cfg.Enabled {
		return out
	}
	badges = CanonicalBadges(badges)
	for _, badge := range badges {
		desc := scoreSources[badge.Source]
		score := math.Round(badge.Value / badge.Scale * 100)
		display := strconv.FormatFloat(score, 'f', 0, 64)
		switch desc.format {
		case "decimal":
			display = strconv.FormatFloat(badge.Value, 'f', 1, 64)
		case "percent":
			display += "%"
		}
		out.Sources = append(out.Sources, PresentedSource{Source: desc.wire, Name: desc.name, Display: display, Score: score, Votes: badge.Votes})
	}
	if b, reason := ResolveSlot(cfg.Audience, cfg.Missing, badges, catalogue); b != nil {
		value := b.Value
		if reason == SlotSelected {
			value = b.PlexValue()
		}
		out.Community = &value
	}
	if b, _ := ResolveSlot(cfg.Critic, cfg.Missing, badges, catalogue); b != nil {
		value := math.Round(b.Value / b.Scale * 100)
		out.Critic = &value
	}
	return out
}
