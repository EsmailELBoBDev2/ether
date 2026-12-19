package pluginitems

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
)

// HasShelfAdmissionWhere reports whether libraryID has a root shelf admission
// row satisfying the caller-supplied viewer join and predicate.
func (s *Service) HasShelfAdmissionWhere(ctx context.Context, libraryID core.LibraryID, viewerJoin, viewerPredicate string) (bool, error) {
	var published bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM plugin_shelf_admission_viewer v "+
		viewerJoin+" WHERE v.library_id=? AND v.view_id=v.library_id AND "+viewerPredicate+")", libraryID).Scan(&published)
	return published, err
}
