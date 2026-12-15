package resolver

import (
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
	"github.com/braedonsaunders/ether/internal/releaseparse"
)

const dailyShowTTL = 30 * 24 * time.Hour

type dailyShowCache struct {
	mu    sync.Mutex
	shows *lru.Cache[core.RatingKey, time.Time]
}

func (c *dailyShowCache) known(req core.SearchRequest, now func() time.Time) bool {
	if now == nil || !req.CanSearchByAirDate() || req.ArrTitleKey == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shows == nil {
		return false
	}
	expires, ok := c.shows.Get(req.ArrTitleKey)
	return ok && now().Before(expires)
}

// EpisodeDateIdentified reports whether title has a date-search hint from
// catalogue metadata or recently observed search results.
func (s *Service) EpisodeDateIdentified(title *core.Title) bool {
	if title == nil {
		return false
	}
	req := searchRequestFor(title)
	return req.CanSearchByAirDate() && (req.Daily || s.dailyShows.known(req, s.now))
}

// hasBroadcastMetadata uses the series labels already carried by the episode.
func hasBroadcastMetadata(t *core.Title) bool {
	for _, labels := range [][]string{t.Genres, t.Keywords} {
		for _, label := range labels {
			switch strings.ToLower(strings.TrimSpace(label)) {
			case "talk", "talk show", "news", "sports entertainment", "sports-entertainment",
				"wrestling", "professional wrestling":
				return true
			}
		}
	}
	return false
}

func (c *dailyShowCache) observe(req core.SearchRequest, rows []core.Release, now func() time.Time) {
	if now == nil || !req.CanSearchByAirDate() || req.ArrTitleKey == 0 {
		return
	}
	for _, rel := range rows {
		if _, dated := releaseparse.DailyEpisodeDate(rel.Info, req); !dated ||
			!numberingTitleMatches(rel, req) ||
			!releaseparse.SeriesYearMatches(episodeSeriesYearFor(rel, nil, req), req.Year) {
			continue
		}
		c.mu.Lock()
		if c.shows == nil {
			c.shows = lru.New[core.RatingKey, time.Time](lru.Options[core.RatingKey, time.Time]{MaxEntries: 4096})
		}
		c.shows.Add(req.ArrTitleKey, now().Add(dailyShowTTL))
		c.mu.Unlock()
		return
	}
}
