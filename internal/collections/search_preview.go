package collections

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

type searchPreviewKey struct{}

// WithSearchPreview selects the bounded candidate path for one-off searches.
func WithSearchPreview(ctx context.Context) context.Context {
	return context.WithValue(ctx, searchPreviewKey{}, true)
}

func IsSearchPreview(ctx context.Context) bool {
	bounded, _ := ctx.Value(searchPreviewKey{}).(bool)
	return bounded
}

// searchCatalogueCandidates seeds the normal evaluator with bounded indexed
// reads. Rules that can narrow the catalogue safely are also used here. The
// evaluator still checks every rule, including exclusions and personal rules.
func (s *Service) searchCatalogueCandidates(ctx context.Context, sp core.CollectionSpec, rules []*rule) ([]core.Title, error) {
	const perType = 500
	filter := core.Filter{LocalOnly: true}
	if sp.Match == MatchAll {
		for _, r := range rules {
			switch {
			case r.field == "genre" && (r.op == "is" || r.op == "in") && len(filter.Genres) == 0:
				filter.Genres = r.tags
			case r.field == "year" && r.op == "between" && len(r.nums) == 2 && filter.YearFrom == 0 && filter.YearTo == 0:
				filter.YearFrom, filter.YearTo = int(r.nums[0]), int(r.nums[1])
			}
		}
	}
	sort, desc := core.SortPopularity, true
	switch sp.Sort {
	case "title", "rating", "released", "added":
		sort, desc = core.SortOrder(sp.Sort), sp.SortDesc
	case "runtime":
		sort, desc = core.SortDuration, sp.SortDesc
	}
	var items []core.Title
	for _, kind := range kindsFor(sp.MediaType) {
		filter.Type = coreType(kind)
		page, err := s.cat.Browse(ctx, core.BrowseQuery{
			Filter: filter, Sort: sort, Desc: desc, Limit: perType, NoTotal: true,
		})
		if err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
	}
	return items, nil
}
