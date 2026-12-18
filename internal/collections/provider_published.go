package collections

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/homepublish"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
)

const providerOutputKind = "watch-providers-v1"
const providerRefreshTTL = 2 * time.Hour
const providerRetryDelay = time.Minute

func providerOutputScope(sp core.CollectionSpec, index int) string {
	// A rule's fetch also depends on its collection's media type, match
	// mode and sibling air date rules pushed down into TMDB Discover.
	configuration, _ := json.Marshal(struct {
		Media, Match   string
		Rules, Exclude []core.CollectionRule
	}{sp.MediaType, sp.Match, sp.Rules, sp.Exclude})
	return fmt.Sprintf("%s:%d:%x", sp.ID, index, sha256.Sum256(configuration))
}

type providerOutput struct {
	stamp homepublish.Stamp
	keys  map[core.RatingKey]bool
}

func (s *Service) publishedProviderSet(ctx context.Context, sp core.CollectionSpec, index int, r *rule, include bool, rules []*rule) (map[core.RatingKey]bool, bool) {
	scope := providerOutputScope(sp, index)
	output, err := reqmemo.Do(ctx, "collections:watch-providers:"+scope, func() (providerOutput, error) {
		var output providerOutput
		var err error
		output.stamp, err = homepublish.Read(ctx, s.db, providerOutputKind, scope, 0, &output.keys)
		return output, err
	})
	if err != nil {
		return nil, false
	}
	if s.api.configured() && (output.stamp.Revision == 0 || s.now().Sub(output.stamp.At) >= providerRefreshTTL) {
		s.queueProviderRefresh(scope, sp, r, include, rules)
	}
	return output.keys, output.stamp.Revision != 0
}

func (s *Service) queueProviderRefresh(scope string, sp core.CollectionSpec, r *rule, include bool, rules []*rule) {
	s.mu.Lock()
	now := time.Now()
	if next := s.providerRefresh[scope]; now.Before(next) || len(s.providerRefresh) >= 64 && !s.trimProviderRefresh(now) {
		s.mu.Unlock()
		return
	}
	if s.providerRefresh == nil {
		s.providerRefresh = make(map[string]time.Time)
	}
	s.providerRefresh[scope] = now.Add(providerRetryDelay)
	s.mu.Unlock()
	s.background.Start(func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(store.WithBackgroundDB(ctx), s.buildBudget)
		defer cancel()
		unlock, acquired, err := store.TrySessionLock(ctx, s.db, "home-providers:"+scope)
		if err != nil || !acquired {
			return
		}
		if unlock != nil {
			defer unlock()
		}
		var prior map[core.RatingKey]bool
		stamp, err := homepublish.Read(ctx, s.db, providerOutputKind, scope, 0, &prior)
		if err != nil || stamp.Revision != 0 && s.now().Sub(stamp.At) < providerRefreshTTL {
			return
		}
		set, _, complete := s.providerSet(ctx, &sp, r, include, rules, func(msg string, args ...any) {
			s.log.Debug("watch-provider refresh", "collection", sp.ID, "detail", fmt.Sprintf(msg, args...))
		})
		if complete {
			if _, err := homepublish.Publish(ctx, s.db, providerOutputKind, scope, s.now(), set); err != nil {
				s.log.Debug("publish watch-provider set", "collection", sp.ID, "err", err)
			}
		}
	})
}

func (s *Service) trimProviderRefresh(now time.Time) bool {
	for key, next := range s.providerRefresh {
		if !now.Before(next) {
			delete(s.providerRefresh, key)
		}
	}
	return len(s.providerRefresh) < 64
}
