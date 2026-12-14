package resolver

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	maxSearchRefills   = 2
	searchRefillBudget = 45 * time.Second
	refillRetryDelay   = 15 * time.Minute
	detailBudgetRetry  = 5 * time.Minute
)

var (
	_ core.SearchCacheRefiller       = (*Service)(nil)
	_ core.WarmupSearchCacheRefiller = (*Service)(nil)

	errSpeculativePaused = errors.New("speculative search paused after a budget refusal")
)

type refillSearchContextKey struct{}

// RefillSearchCache recovers picker candidates for a viewer's open detail
// page using its own detail allowance. It never waits for capacity.
func (s *Service) RefillSearchCache(title *core.Title) <-chan struct{} {
	return s.startSearchRefill(title, true)
}

// RefillWarmupSearchCache recovers picker candidates for a remembered source.
func (s *Service) RefillWarmupSearchCache(title *core.Title) <-chan struct{} {
	return s.refillSearchCache(title)
}

func (s *Service) refillSearchCache(title *core.Title) <-chan struct{} {
	return s.startSearchRefill(title, false)
}

func (s *Service) startSearchRefill(title *core.Title, detail bool) <-chan struct{} {
	if title == nil || title.Key.IsPluginKey() {
		return nil
	}
	req := s.cachedSearchRequest(title)
	queryKey := searchCacheKey(req)
	key := queryKey
	if detail {
		key += "/detail"
	}
	s.bgMu.Lock()
	defer s.bgMu.Unlock()
	if s.bgClosed {
		return nil
	}
	if done := s.refills[key]; done != nil {
		return done
	}
	if !detail && s.refills[queryKey+"/detail"] != nil {
		return s.refills[queryKey+"/detail"]
	}
	if s.now().Before(s.refillRetryAfter[key]) || len(s.refills) >= maxSearchRefills || s.activeLiveSearch(queryKey) != nil {
		return nil
	}
	if entry, cached := s.searchEntryFor(req); cached && (!detail || !entry.incomplete && len(entry.results) > 0) {
		return nil
	}
	if s.refills == nil {
		s.refills = make(map[string]chan struct{})
	}
	done := make(chan struct{})
	s.refills[key] = done
	searchCtx := core.WithIndexerPurpose(s.bgCtx, core.IndexerPurposeDetail)
	var write *searchWrite
	if !detail {
		write = s.beginSearchWrite(req)
		searchCtx = core.WithUnattendedSearch(core.WithIndexerPurpose(s.bgCtx, core.IndexerPurposeWarmup))
		searchCtx = context.WithValue(searchCtx, refillSearchContextKey{}, write)
	}
	ctx, cancel := context.WithTimeout(searchCtx, searchRefillBudget)
	s.bgWG.Add(1)
	go func() {
		defer s.bgWG.Done()
		defer close(done)
		defer cancel()
		if write != nil {
			defer s.endSearchWrite(write)
		}
		if detail {
			req = s.explicitNumberedRequest(ctx, s.searchRequest(ctx, title))
		}
		entry, _ := s.searchEntryFor(req)
		fresh := detail && (entry.incomplete || s.searchNeedsRefresh(ctx, title, req))
		results, _, err := s.searchCached(ctx, req, fresh)
		if err == nil && len(results) > 0 {
			s.warmReleaseTitlesForSearch(title, req, results)
		}
		s.bgMu.Lock()
		defer s.bgMu.Unlock()
		if s.refills[key] != done {
			return
		}
		delete(s.refills, key)
		if err != nil && ctx.Err() == nil {
			if s.refillRetryAfter == nil {
				s.refillRetryAfter = make(map[string]time.Time)
			}
			boundMap(s.refillRetryAfter, maxSearchCache, func(until time.Time) bool { return !s.now().Before(until) })
			s.refillRetryAfter[key] = s.now().Add(refillRetryDelay)
		}
	}()
	return done
}

func (s *Service) speculativeBudgetPaused(ctx context.Context) bool {
	if !core.SpeculativeIndexerWork(ctx) {
		return false
	}
	purpose := core.IndexerPurpose(ctx)
	s.bgMu.Lock()
	until := s.speculativeBudgetUntil[purpose]
	s.bgMu.Unlock()
	return s.now().Before(until)
}

func (s *Service) noteSpeculativeBudgetExhausted(ctx context.Context) {
	if !core.SpeculativeIndexerWork(ctx) {
		return
	}
	purpose := core.IndexerPurpose(ctx)
	s.bgMu.Lock()
	if s.speculativeBudgetUntil == nil {
		s.speculativeBudgetUntil = make(map[string]time.Time)
	}
	s.speculativeBudgetUntil[purpose] = s.now().Add(detailBudgetRetry)
	s.bgMu.Unlock()
}
