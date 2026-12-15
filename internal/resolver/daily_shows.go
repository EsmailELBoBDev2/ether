package resolver

import (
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

// Learn from a majority of distinct single-episode names for this series.
// A stray date on a repost or a namesake's results should not switch searches.
func (c *dailyShowCache) observe(req core.SearchRequest, rows []core.Release, now func() time.Time) {
	if now == nil || !req.CanSearchByAirDate() || req.ArrTitleKey == 0 || len(rows) < 2 {
		return
	}
	seen := make(map[string]bool)
	var dated int
	for _, rel := range rows {
		info := rel.Info
		if rel.Name == "" || info.FullSeason || len(info.Seasons) > 1 || len(info.Episodes) > 1 ||
			(len(info.Episodes) == 0 && info.AirDate == "") || !numberingTitleMatches(rel, req) {
			continue
		}
		name := releaseparse.NormalizeTitle(rel.Name)
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, daily := releaseparse.DailyEpisodeDate(info, req); daily {
			dated++
		}
	}
	if dated < 2 || dated <= len(seen)/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shows == nil {
		c.shows = lru.New[core.RatingKey, time.Time](lru.Options[core.RatingKey, time.Time]{MaxEntries: 4096})
	}
	c.shows.Add(req.ArrTitleKey, now().Add(dailyShowTTL))
}
