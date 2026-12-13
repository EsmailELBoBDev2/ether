package dvr

import (
	"strconv"
	"strings"
	"time"
)

type ProgrammeKind uint8

const (
	ProgrammeUnknown ProgrammeKind = iota
	ProgrammeMovie
	ProgrammeEpisode
	ProgrammeOther
)

// ClassifyProgramme prefers the guide's explicit type, then episode numbers
// and film genres. Unknown listings can still match a title-only movie rule.
func ClassifyProgramme(mediaType string, episode int, genres []string) ProgrammeKind {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		return ProgrammeMovie
	case "episode", "show", "series":
		return ProgrammeEpisode
	case "clip", "segment", "sports", "news", "music":
		return ProgrammeOther
	}
	if episode > 0 {
		return ProgrammeEpisode
	}
	for _, genre := range genres {
		switch strings.ToLower(strings.TrimSpace(genre)) {
		case "movie", "movies", "film":
			return ProgrammeMovie
		}
	}
	return ProgrammeUnknown
}

func (p Programme) IsMovie() bool {
	return ClassifyProgramme(p.MediaType, p.Episode, p.Genres) == ProgrammeMovie
}

// ShowIdentity returns the guide GUID, when present, or a normalized title.
func (p Programme) ShowIdentity() (value string, hasGUID bool) {
	if p.ShowGUID != "" {
		return p.ShowGUID, true
	}
	return NormTitle(p.Show()), false
}

// Year is the release year, or 0 when the guide supplies no date.
func (p Programme) Year() int {
	if p.ReleasedMS == 0 && !p.ReleaseDateKnown {
		return 0
	}
	return time.UnixMilli(p.ReleasedMS).UTC().Year()
}

// EpisodeKey identifies the content of an airing across repeats and channels.
// Listings without enough identity evidence only dedupe the same slot.
func EpisodeKey(p Programme) string {
	if p.GUID != "" {
		return "guid:" + p.GUID
	}
	show, guid := p.ShowIdentity()
	if p.IsMovie() {
		return "movie:" + NormTitle(p.Title) + ":" + strconv.Itoa(p.Year())
	}
	if p.Episode > 0 {
		prefix := "ep:"
		if guid {
			prefix = "show-ep:"
		}
		return prefix + show + ":" + strconv.Itoa(p.Season) + ":" + strconv.Itoa(p.Episode)
	}
	if title := NormTitle(p.EpisodeTitle); title != "" && title != NormTitle(p.Show()) {
		if guid {
			return "show-title:" + strconv.Quote(show) + ":" + title
		}
		return "title:" + show + ":" + title
	}
	return AiringKey(p)
}
