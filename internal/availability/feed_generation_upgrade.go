package availability

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/braedonsaunders/ether/internal/newznab"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("availability", 13, `CREATE TABLE availability_feed_generation_upgrades (version INTEGER PRIMARY KEY);`)
}

// MigrateFeedGenerations runs before availability starts, after runtime indexer
// configuration (including generated plugin sources) is available. The marker
// and all rekeys commit together. PostgreSQL waits on the unique marker row
// if another node is doing the migration. SQLite serializes the write transaction.
func MigrateFeedGenerations(ctx context.Context, db *sql.DB, upgrades []newznab.FeedGenerationUpgrade) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT INTO availability_feed_generation_upgrades(version) VALUES(1) ON CONFLICT(version) DO NOTHING`)
	if err != nil {
		return err
	}
	claimed, err := res.RowsAffected()
	if err != nil || claimed == 0 {
		return err
	}
	for _, u := range upgrades {
		for _, table := range []string{"availability_feeds", "availability_releases", "availability_feed_items"} {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET generation=? WHERE source_id=? AND generation=?`, u.Current, u.SourceID, u.Previous); err != nil {
				return fmt.Errorf("rekey %s: %w", table, err)
			}
		}
		// The generation is part of the match key. Keep a single copy if a
		// match already exists under the destination generation.
		if _, err := tx.ExecContext(ctx, `INSERT INTO availability_feed_matches(source_id,generation,release_id,rating_key)
SELECT source_id,?,release_id,rating_key FROM availability_feed_matches WHERE source_id=? AND generation=?
ON CONFLICT(source_id,generation,release_id,rating_key) DO NOTHING`, u.Current, u.SourceID, u.Previous); err != nil {
			return fmt.Errorf("copy feed matches: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM availability_feed_matches WHERE source_id=? AND generation=?`, u.SourceID, u.Previous); err != nil {
			return fmt.Errorf("remove rekeyed feed matches: %w", err)
		}
	}
	return tx.Commit()
}
