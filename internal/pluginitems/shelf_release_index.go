package pluginitems

import (
	"context"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	// Version 78 copied every text value of every item into its own table
	// in the migration, and these components built its indexes. Shelf
	// postings replace all of it, so the versions stay and do nothing: a
	// database that never ran them has nothing to build, and one that did
	// has its table retired online.
	const order = "plugin_shelf_projection_order"
	const schemaVersion = 78
	store.RegisterAfterVersion(order, 3, "pluginitems", schemaVersion)
	store.Register(order, 1, "")
	store.Register(order, 3, "")
	store.RegisterAfterVersion(shelfProjectionBackfill, 1, order, 3)
	store.Register(shelfProjectionBackfill, 1, "")
	const seek = "plugin_shelf_projection_seek"
	store.RegisterAfterVersion(seek, 1, shelfProjectionBackfill, 1)
	store.Register(seek, 1, "")
	store.Register("pluginitems", schemaVersion, "")
}

func shelfGenresAllBlocked(values, blocked []string) bool {
	if len(values) == 0 || len(blocked) == 0 {
		return false
	}
	for _, value := range values {
		found := false
		for _, genre := range blocked {
			if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(genre)) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *Service) shelfProjectionReady(ctx context.Context, version int) (bool, error) {
	if store.DialectOf(s.db) != store.Postgres {
		return true, nil
	}
	return reqmemo.Do(ctx, fmt.Sprintf("plugin-shelf-projection-ready:%p:%d", s, version), func() (bool, error) {
		var ready bool
		err := s.catalogueReader(ctx).QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM schema_migrations WHERE component='plugin_shelf_projection_backfill' AND version=?)
			AND (CAST(? AS INTEGER)<>1 OR EXISTS(
				SELECT 1 FROM schema_migrations WHERE component='plugin_shelf_projection_seek' AND version=1))`, version, version).Scan(&ready)
		return ready, err
	})
}
