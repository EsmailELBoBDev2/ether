package resolver

import (
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

type seasonReleaseKey struct {
	show   core.RatingKey
	order  core.EpisodeOrder
	season int
}

type seasonReleaseNumbers struct {
	highest int
	expires time.Time
}

// rememberSeasonReleaseNumbers keeps just the highest number from already
// returned search rows. Do this before ranking drops other episodes.
func (s *Service) rememberSeasonReleaseNumbers(req core.SearchRequest, rows []core.Release) {
	if req.Type != core.TypeEpisode || req.ArrTitleKey == 0 || req.ManualQuery != "" || req.ReleaseAliasesOnly {
		return
	}
	var highest int
	for _, r := range rows {
		info := r.Info
		if len(info.Seasons) != 1 || info.Seasons[0] != req.Season || info.FullSeason ||
			info.CourRelative || len(info.Episodes) == 0 || r.GrantedLocalFile() {
			continue
		}
		if _, conflict := releaseparse.CompareTitleIDs(r.TitleIDs, req.IDs); conflict && !r.TitleIDsEchoed {
			continue
		}
		if !releaseparse.TitleMatchesAny(info, req.Title, req.AlternativeTitles) &&
			!releaseparse.TitleMatches(info, req.OriginalTitle) && !releaseparse.TitleMatches(info, req.EnglishTitle) {
			continue
		}
		highest = max(highest, slices.Max(info.Episodes))
	}
	if highest <= 0 {
		return
	}
	key := seasonReleaseKey{req.ArrTitleKey, req.EffectiveEpisodeOrder(), req.Season}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.seasonReleaseNumbers[key]; now.Before(old.expires) && old.highest >= highest {
		return
	}
	if s.seasonReleaseNumbers == nil {
		s.seasonReleaseNumbers = make(map[seasonReleaseKey]seasonReleaseNumbers)
	}
	boundMap(s.seasonReleaseNumbers, maxSearchCache, func(entry seasonReleaseNumbers) bool { return !now.Before(entry.expires) })
	s.seasonReleaseNumbers[key] = seasonReleaseNumbers{highest, now.Add(s.searchTTL())}
}

// HighestKnownSeasonReleaseEpisode is a cache-only lookup for playback.
func (s *Service) HighestKnownSeasonReleaseEpisode(t *core.Title) int {
	key := seasonReleaseKey{t.EpisodeShowKey(), t.EpisodeOrder.Normalized(), t.Season}
	s.mu.RLock()
	entry := s.seasonReleaseNumbers[key]
	s.mu.RUnlock()
	if !s.now().Before(entry.expires) {
		return 0
	}
	return entry.highest
}
