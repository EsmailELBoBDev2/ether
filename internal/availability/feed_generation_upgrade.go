package availability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/braedonsaunders/ether/internal/newznab"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("availability", 13, `CREATE TABLE availability_feed_generation_upgrades (version INTEGER PRIMARY KEY);`)
	store.Register("availability", 14, `
CREATE TABLE availability_feed_generation_sources (
 source_id TEXT NOT NULL, previous TEXT NOT NULL, current_generation TEXT NOT NULL,
 PRIMARY KEY(source_id,previous,current_generation)
);`)
}

// MigrateFeedGenerations commits each source independently so a source whose
// configuration is unavailable can be retried on the next start.
func MigrateFeedGenerations(ctx context.Context, db *sql.DB, upgrades []newznab.FeedGenerationUpgrade) error {
	var failures []error
	for _, u := range upgrades {
		if err := migrateFeedGeneration(ctx, db, u); err != nil {
			failures = append(failures, fmt.Errorf("source %s: %w", u.SourceID, err))
		}
	}
	return errors.Join(failures...)
}

func migrateFeedGeneration(ctx context.Context, db *sql.DB, u newznab.FeedGenerationUpgrade) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `INSERT INTO availability_feed_generation_sources(source_id,previous,current_generation) VALUES(?,?,?)
ON CONFLICT(source_id,previous,current_generation) DO NOTHING`, u.SourceID, u.Previous, u.Current)
	if err != nil {
		return err
	}
	claimed, err := res.RowsAffected()
	if err != nil || claimed == 0 {
		return err
	}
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

	return tx.Commit()
}
