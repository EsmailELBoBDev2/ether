package catalog

import (
	"context"
	"database/sql"
)

// RebuildCollectionReleaseProjection is shared with logical restore and the
// SQLite tier swap, which replaces the catalogue without row-level deletes.
func RebuildCollectionReleaseProjection(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		"DELETE FROM collections_release_projection",
		"INSERT INTO collections_release_projection SELECT id,owner_user_id,browse_type,release_at FROM collections_release_source",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func rebuildCollectionReleaseAfterTierSwap(ctx context.Context, tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='collections_release_projection')").Scan(&exists); err != nil || !exists {
		return err
	}
	return RebuildCollectionReleaseProjection(ctx, tx)
}
