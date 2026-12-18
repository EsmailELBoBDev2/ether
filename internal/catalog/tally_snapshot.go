package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/store"
)

// The shared database emits one identical notification per committed
// transaction, including writes from nodes running older application code.
func init() {
	store.Register("catalog", 103, "")
	store.RegisterDialect("catalog", 103, store.Postgres, `
CREATE FUNCTION ether_catalog_tallies_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	PERFORM pg_notify('ether_cache_invalidation', TG_TABLE_SCHEMA || chr(10) || 'catalog-tallies');
	RETURN NULL;
END $$;
CREATE TRIGGER ether_catalog_stats_delta AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_stats_tally_delta
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_stats_base AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_stats_tally
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_known_episodes AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_show_episodes
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_release_boundary AFTER UPDATE OF released_ts, last_air_ts, content_rating, enforcement_rating ON catalog_titles
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
`)

	// A catalogue sync can change the library without moving any of the
	// existing dashboard tally buckets. Notify on membership writes too.
	const browseComponent = "catalog_browse_invalidation"
	store.RegisterAfter(browseComponent, "catalog")
	store.Register(browseComponent, 1, "")
	store.RegisterDialect(browseComponent, 1, store.Postgres, `
DROP TRIGGER ether_catalog_release_boundary ON catalog_titles;
CREATE TRIGGER ether_catalog_browse_title_change AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_titles
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_browse_genre_change AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_genres
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_browse_owner_tag_change AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_owner_tags
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
`)

	store.Register(browseComponent, 2, "")
	store.RegisterDialect(browseComponent, 2, store.Postgres, `
CREATE TABLE catalog_commit_revision (
	id BIGINT PRIMARY KEY CHECK (id=1),
	revision BIGINT NOT NULL
);
INSERT INTO catalog_commit_revision VALUES (1, 0);
CREATE TABLE catalog_commit_pending (xid BIGINT PRIMARY KEY);
CREATE OR REPLACE FUNCTION ether_catalog_tallies_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF current_setting('ether.catalog_commit_queued', true) IS DISTINCT FROM TG_TABLE_SCHEMA THEN
		INSERT INTO catalog_commit_pending VALUES (txid_current()) ON CONFLICT DO NOTHING;
		PERFORM set_config('ether.catalog_commit_queued', TG_TABLE_SCHEMA, true);
		PERFORM pg_notify('ether_cache_invalidation', TG_TABLE_SCHEMA || chr(10) || 'catalog-tallies');
	END IF;
	RETURN NULL;
END $$;

-- The derived tally tables are written by row triggers. Signal from their
-- source statements instead. Folding a tally does not change its total.
DROP TRIGGER ether_catalog_stats_delta ON catalog_stats_tally_delta;
DROP TRIGGER ether_catalog_stats_base ON catalog_stats_tally;
DROP TRIGGER ether_catalog_known_episodes ON catalog_show_episodes;
CREATE TRIGGER ether_catalog_home_release_change AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_home_release
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
CREATE TRIGGER ether_catalog_collections_change AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog_collections
	FOR EACH STATEMENT EXECUTE FUNCTION ether_catalog_tallies_changed();
`)
	// Each writer inserts a transaction-private marker. Listeners fold
	// committed markers separately, outside the catalogue transaction.
	store.RegisterLocalTable("catalog_commit_revision")
	store.RegisterLocalTable("catalog_commit_pending")

	// SQLite has no commit notification. The revision lives in the same
	// transaction as the tallies, including direct writes and rebuilds.
	const bump = "BEGIN UPDATE catalog_stats_revision SET revision=revision+1 WHERE id=1; END;"
	sqlite := `
CREATE TABLE catalog_stats_revision (id INTEGER PRIMARY KEY CHECK (id=1), revision INTEGER NOT NULL);
INSERT INTO catalog_stats_revision (id, revision) VALUES (1, 0);
`
	for _, table := range []string{"catalog_stats_tally", "catalog_stats_tally_delta"} {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			sqlite += "CREATE TRIGGER " + table + "_revision_" + op + " AFTER " + op + " ON " + table + " " + bump + "\n"
		}
	}
	// Moving a release date can change the dashboard's upcoming deduction
	// without moving the movie between tally buckets.
	sqlite += `CREATE TRIGGER catalog_stats_revision_release AFTER UPDATE OF released_ts ON catalog_titles
WHEN OLD.released_ts IS NOT NEW.released_ts ` + bump
	store.Register("catalog", 104, sqlite)
	store.RegisterDialect("catalog", 104, store.Postgres, "")
	store.RegisterLocalTable("catalog_stats_revision")
}

type tallySnapshot struct {
	generation tallySnapshotGeneration
	kinds      map[string]int
}

type tallySnapshotGeneration struct {
	local, sqlite uint64
}

func (c *Catalog) readTallySnapshotGeneration(ctx context.Context) (tallySnapshotGeneration, bool, error) {
	gen := tallySnapshotGeneration{local: c.writeGen.Load()}
	if err := ctx.Err(); err != nil {
		return gen, false, err
	}
	if store.DialectOf(c.db) == store.Postgres {
		// Without a listener, SQL writes may never reach the local generation.
		return gen, c.writeGen.following(), nil
	}
	err := c.db.QueryRowContext(ctx, store.SQLiteOnly+`SELECT revision FROM catalog_stats_revision WHERE id=1`).Scan(&gen.sqlite)
	return gen, err == nil, err
}

func (c *Catalog) tallyKinds(ctx context.Context) (map[string]int, error) {
	gen, cacheable, err := c.readTallySnapshotGeneration(ctx)
	if err != nil {
		return nil, err
	}
	c.cacheMu.RLock()
	cached := c.tallySnapshot
	c.cacheMu.RUnlock()
	if cacheable && cached.kinds != nil && cached.generation == gen {
		return cached.kinds, nil
	}
	rows, err := c.db.QueryContext(ctx, "SELECT kind,CAST(SUM(n) AS BIGINT) FROM ("+statsSumSQL+") tally GROUP BY kind")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kinds := make(map[string]int)
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, err
		}
		kinds[kind] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	c.cacheMu.Lock()
	if cacheable && c.writeGen.Load() == gen.local {
		c.tallySnapshot = tallySnapshot{gen, kinds}
	}
	c.cacheMu.Unlock()
	return kinds, nil
}
