package catalog

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "catalog_browse_total_repair"
	store.RegisterAfter(component, "catalog", "catalog_episode_library_count")
	store.Register(component, 1, "")
	store.RegisterDialect(component, 1, store.Postgres, `
LOCK TABLE catalog_titles, catalog_genres, catalog_show_episodes IN SHARE ROW EXCLUSIVE MODE;
CREATE TRIGGER ether_catalog_browse_title_change AFTER INSERT OR DELETE OR UPDATE OR TRUNCATE ON catalog_titles
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_browse_genre_change AFTER INSERT OR DELETE OR UPDATE OR TRUNCATE ON catalog_genres
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
`)
	store.RegisterSQLiteApply(component, 1, rebuildBrowseTotals)
	store.RegisterPostgresApply(component, 1, func(ctx context.Context, tx *sql.Tx) error {
		if err := store.LockKey(ctx, store.Postgres, tx, "catalog-browse-tally-fold"); err != nil {
			return err
		}
		if err := rebuildBrowseTotals(ctx, tx); err != nil {
			return err
		}
		// Existing peers must also discard cached episode counts and pages.
		_, err := tx.ExecContext(ctx, "SELECT pg_notify('ether_cache_invalidation', current_schema() || chr(10) || 'catalog-tallies')")
		return err
	})
}

// Rebuild the published totals from their stored inputs in the upgrade
// transaction. Later sync writes continue to maintain them through triggers.
func rebuildBrowseTotals(ctx context.Context, tx *sql.Tx) error {
	if err := rebuildBrowseTally(ctx, tx); err != nil {
		return err
	}
	if err := rebuildBrowsableCount(ctx, tx); err != nil {
		return err
	}
	return rebuildEpisodeLibraryCount(ctx, tx)
}
