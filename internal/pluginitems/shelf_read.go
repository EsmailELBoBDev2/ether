package pluginitems

import "context"

type shelfAdmissionMemoKey struct{}

// One cell a policy reads.
type shelfReadCell struct {
	id    int64
	level string
}

// shelfIndexRead is what a request knows about one policy's part of the
// index.
type shelfIndexRead struct{}

// shelfAdmissionRead says how a page is read from the index.
type shelfAdmissionRead struct {
	served bool
	cells  []shelfReadCell
}

// shelfAdmissionForBrowse decides whether a page can be read from the index.
// Nothing is read from it yet: every page uses the exact predicate, as it
// does for a viewer nobody has published.
func (s *Service) shelfAdmissionForBrowse(ctx context.Context, q BrowseQuery, rank TitleRankPolicy, level, col string, desc bool) (shelfAdmissionRead, error) {
	return shelfAdmissionRead{}, nil
}

func (p browseQueryPlan) shelfPage(pg bool, cols, where string, args []any, order string, limit int) (string, []any, bool) {
	return "", nil, false
}
