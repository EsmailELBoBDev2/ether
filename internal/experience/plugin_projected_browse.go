package experience

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/libraryfilter"
)

type pluginProjectedPredicateKey struct{}

type projectedPredicate struct {
	library core.LibraryID
	where   string
	args    []any
}

// PluginProjectedPredicate returns the host-compiled viewer predicate for a
// scoped browse. Protocol requests cannot supply SQL.
func PluginProjectedPredicate(ctx context.Context, library core.LibraryID) (string, []any) {
	p, _ := ctx.Value(pluginProjectedPredicateKey{}).(projectedPredicate)
	if p.library != library {
		return "", nil
	}
	return p.where, p.args
}

func (s *Service) pluginProjectedBrowseContext(ctx context.Context, v *core.User, lib core.Library, q frontend.ItemQuery) context.Context {
	source, ok := s.d.PluginLibraries.(interface {
		ProjectedBrowsePredicate(context.Context, core.Library, frontend.ItemQuery, *libraryfilter.Filter, time.Time, time.Time) (string, []any, bool)
	})
	if !ok || !IndexedPluginLibraryBrowse(lib, q) || s.d.FlatPluginBrowseRules == nil || s.d.PageExclusions == nil {
		return ctx
	}
	policy, oldest, upcoming, ok := s.d.FlatPluginBrowseRules(v)
	if !ok {
		return ctx
	}
	where, args, ok := source.ProjectedBrowsePredicate(ctx, lib, q, policy, oldest, upcoming)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, pluginProjectedPredicateKey{}, projectedPredicate{lib.ID, where, args})
}

type skipProjectedCountKey struct{}

func (s *Service) projectedCountKey(ctx context.Context, v *core.User, lib core.Library, q frontend.ItemQuery) string {
	if v == nil || !IndexedPluginLibraryBrowse(lib, q) || q.NoTotal || q.PluginScanLimit > 0 ||
		ctx.Value(skipProjectedCountKey{}) != nil ||
		s.d.PluginBrowsePolicyEpoch == nil {
		return ""
	}
	r, ok := s.d.PluginLibraries.(PluginCatalogRevision)
	if !ok {
		return ""
	}
	data, ok := r.CatalogRevision(ctx)
	if !ok {
		return ""
	}
	policy, err := s.d.PluginBrowsePolicyEpoch(ctx, v)
	if err != nil || policy == "" {
		return ""
	}
	var rules int64
	if s.d.ViewerRules != nil {
		rules, _ = s.d.ViewerRules(v)
	}
	var hidden []core.RatingKey
	if s.d.HiddenRecordingCopies != nil {
		hidden, err = s.d.HiddenRecordingCopies(ctx, v.ID)
		if err != nil {
			return ""
		}
		hidden = slices.Clone(hidden)
		slices.Sort(hidden)
	}
	q.Sort, q.Desc, q.Offset, q.Limit, q.IndexedOnly = "", false, 0, 0, false
	shape, err := json.Marshal(q)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d:%s:%s:%v:%s", lib.ID, v.ID, data, rules, policy, v.MaxContentRating, hidden, shape)
}

// projectedCount shares a cold count between concurrent requests for the
// same visibility and catalogue snapshot identity.
func (s *Service) projectedCount(ctx context.Context, key string) (int, bool, func(int, bool), error) {
	if key == "" {
		return 0, false, nil, nil
	}
	for {
		s.pluginCountMu.Lock()
		if total, ok := s.pluginCounts[key]; ok {
			s.pluginCountMu.Unlock()
			return total, true, nil, nil
		}
		if pending := s.pluginCounting[key]; pending != nil {
			s.pluginCountMu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return 0, false, nil, ctx.Err()
			}
		}
		pending := make(chan struct{})
		if s.pluginCounting == nil {
			s.pluginCounting = make(map[string]chan struct{})
		}
		s.pluginCounting[key] = pending
		s.pluginCountMu.Unlock()
		return 0, false, func(total int, exact bool) {
			s.pluginCountMu.Lock()
			defer s.pluginCountMu.Unlock()
			if exact {
				if len(s.pluginCounts) >= 1024 {
					clear(s.pluginCounts)
				}
				if s.pluginCounts == nil {
					s.pluginCounts = make(map[string]int)
				}
				s.pluginCounts[key] = total
			}
			delete(s.pluginCounting, key)
			close(pending)
		}, nil
	}
}
