package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/clusterbus"
	"github.com/braedonsaunders/ether/internal/store"
)

// The shared database emits one identical notification per committed
// transaction, including writes from nodes running older application code.
func init() {
	store.Register("catalog", 102, "")
	store.RegisterDialect("catalog", 102, store.Postgres, `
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
}

type tallySnapshot struct {
	generation uint64
	kinds      map[string]int
}

// FollowTallyChanges invalidates generation-keyed counts and pages on a
// database commit or when the cluster reconnects after missed commits.
func (c *Catalog) FollowTallyChanges(bus clusterbus.Bus) func() {
	if bus == nil {
		return func() {}
	}
	invalidate := func([]byte) { c.tallyGen.Add(1) }
	changed := bus.Subscribe("catalog-tallies", invalidate)
	resync := bus.Subscribe(clusterbus.TopicResync, invalidate)
	return func() { changed(); resync() }
}

func (c *Catalog) tallyGeneration() uint64 {
	return c.ContentGeneration() + c.tallyGen.Load()
}

func (c *Catalog) tallyKinds(ctx context.Context) (map[string]int, error) {
	gen := c.tallyGeneration()
	c.cacheMu.RLock()
	cached := c.tallySnapshot
	c.cacheMu.RUnlock()
	if cached.kinds != nil && cached.generation == gen {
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
	if c.tallyGeneration() == gen {
		c.tallySnapshot = tallySnapshot{gen, kinds}
	}
	c.cacheMu.Unlock()
	return kinds, nil
}
