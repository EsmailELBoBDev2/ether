package experience

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (s *Service) SearchTypeAhead(ctx context.Context, v *core.Viewer, d core.Device, query string, q frontend.ItemQuery) (frontend.TypeAheadPage, error) {
	if q.Limit <= 0 {
		q.Limit = frontend.TypeAheadMaxCards
	}
	q.Limit = min(q.Limit, frontend.TypeAheadMaxCards)
	ctx = core.WithSearchSummaryFacts(core.WithSearchLocalOnly(ctx))
	page, confident, err := s.search(ctx, v, d, query, q, true)
	if err != nil {
		return frontend.TypeAheadPage{}, err
	}
	return frontend.TypeAheadPage{
		SearchPage: page,
		Confident:  confident,
		Exact:      namesExactTitle(query, page.Page.Items),
	}, nil
}

var _ frontend.TypeAheadSearcher = (*Service)(nil)
