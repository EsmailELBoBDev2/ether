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
		q.Watched != nil || q.Resumable || q.Favorite != nil ||
		len(q.Filter.TabRules) > 0 || ctx.Value(skipProjectedCountKey{}) != nil ||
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

func (s *Service) projectedCount(key string) (int, bool) {
	if key == "" {
		return 0, false
	}
	s.pluginCountMu.Lock()
	defer s.pluginCountMu.Unlock()
	total, ok := s.pluginCounts[key]
	return total, ok
}

func (s *Service) rememberProjectedCount(key string, count int) {
	s.pluginCountMu.Lock()
	defer s.pluginCountMu.Unlock()
	if len(s.pluginCounts) >= 1024 {
		clear(s.pluginCounts)
	}
	if s.pluginCounts == nil {
		s.pluginCounts = make(map[string]int)
	}
	s.pluginCounts[key] = count
}
