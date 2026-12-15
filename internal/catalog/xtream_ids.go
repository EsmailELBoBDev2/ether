package catalog

import (
	"context"
	"database/sql"

	"github.com/braedonsaunders/ether/internal/frontend/compactids"
	"github.com/braedonsaunders/ether/internal/store"
)

const xtreamCatalogRefs = `SELECT CAST(key AS TEXT) AS ref FROM catalog_titles WHERE type IN ('movie','show','season','episode')`

// RegisterXtreamIDs installs the catalogue-side migration for hosts serving Xtream.
func RegisterXtreamIDs() {
	// Xtream clients require positive signed 32-bit identities for all kinds
	// of VOD item. Assign those IDs as catalogue records arrive so an export
	// can use the same durable mapping as detail and playback without writing.
	store.RegisterAfter("xtream_catalog_ids", "catalog", "frontend_compact_ids")
	backfill := compactids.SeedXtreamSQL("item", xtreamCatalogRefs)
	store.Register("xtream_catalog_ids", 1, backfill+`
CREATE TRIGGER xtream_catalog_item_id AFTER INSERT ON catalog_titles
 WHEN NEW.type IN ('movie','show','season','episode') AND NOT EXISTS (
   SELECT 1 FROM frontend_compact_ids WHERE surface='xtream' AND kind='item' AND ref=CAST(NEW.key AS TEXT))
BEGIN
 SELECT RAISE(ABORT, 'Xtream item identity namespace exhausted') WHERE EXISTS (
   SELECT 1 FROM frontend_compact_id_counters WHERE surface='xtream' AND kind='item' AND last_id>=2147483647);
 UPDATE frontend_compact_id_counters SET last_id=last_id+1 WHERE surface='xtream' AND kind='item';
 INSERT INTO frontend_compact_ids(surface,kind,ref,id)
 SELECT 'xtream','item',CAST(NEW.key AS TEXT),last_id
 FROM frontend_compact_id_counters WHERE surface='xtream' AND kind='item';
END;
`)
	store.RegisterDialect("xtream_catalog_ids", 1, store.Postgres, backfill+`
CREATE FUNCTION xtream_catalog_item_id() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE allocated BIGINT;
BEGIN
 IF EXISTS (SELECT 1 FROM frontend_compact_ids WHERE surface='xtream' AND kind='item' AND ref=CAST(NEW.key AS TEXT)) THEN
   RETURN NULL;
 END IF;
 UPDATE frontend_compact_id_counters SET last_id=last_id
 WHERE surface='xtream' AND kind='item';
 IF NOT EXISTS (SELECT 1 FROM frontend_compact_ids WHERE surface='xtream' AND kind='item' AND ref=CAST(NEW.key AS TEXT)) THEN
   UPDATE frontend_compact_id_counters SET last_id=last_id+1
   WHERE surface='xtream' AND kind='item' AND last_id<2147483647 RETURNING last_id INTO allocated;
   IF NOT FOUND THEN RAISE EXCEPTION 'Xtream item identity namespace exhausted'; END IF;
   INSERT INTO frontend_compact_ids(surface,kind,ref,id) VALUES('xtream','item',CAST(NEW.key AS TEXT),allocated);
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER xtream_catalog_item_id AFTER INSERT ON catalog_titles
 FOR EACH ROW WHEN (NEW.type IN ('movie','show','season','episode')) EXECUTE FUNCTION xtream_catalog_item_id();
`)
	store.Register("xtream_catalog_ids", 2, "SELECT 1;")
	store.RegisterDialect("xtream_catalog_ids", 2, store.Postgres, `
CREATE FUNCTION catalog_allocate_xtream_items(keys BIGINT[]) RETURNS void LANGUAGE plpgsql AS $$
DECLARE refs TEXT[]; allocated BIGINT;
BEGIN
 IF NOT EXISTS (
  SELECT 1 FROM unnest(keys) AS k(key)
  WHERE NOT EXISTS (SELECT 1 FROM frontend_compact_ids WHERE surface='xtream' AND kind='item' AND ref=k.key::text)
 ) THEN RETURN; END IF;

 -- Use the same counter lock as the frontend allocator. Recheck after
 -- taking the lock so concurrent allocations keep their existing IDs.
 PERFORM 1 FROM frontend_compact_id_counters WHERE surface='xtream' AND kind='item' FOR NO KEY UPDATE;
 SELECT array_agg(k.key::text ORDER BY k.position) INTO refs
 FROM unnest(keys) WITH ORDINALITY AS k(key,position)
 WHERE NOT EXISTS (SELECT 1 FROM frontend_compact_ids WHERE surface='xtream' AND kind='item' AND ref=k.key::text);
 IF refs IS NULL THEN RETURN; END IF;
 UPDATE frontend_compact_id_counters SET last_id=last_id+cardinality(refs)
 WHERE surface='xtream' AND kind='item' AND last_id<=2147483647-cardinality(refs)
 RETURNING last_id INTO allocated;
 IF NOT FOUND THEN RAISE EXCEPTION 'Xtream item identity namespace exhausted'; END IF;
 INSERT INTO frontend_compact_ids(surface,kind,ref,id)
 SELECT 'xtream','item',r.ref,allocated-cardinality(refs)+r.position
 FROM unnest(refs) WITH ORDINALITY AS r(ref,position);
END $$;

CREATE OR REPLACE FUNCTION xtream_catalog_item_id() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF current_setting('ether.defer_xtream_items', true) IS DISTINCT FROM 'on' THEN
  PERFORM catalog_allocate_xtream_items(ARRAY(
   SELECT key FROM inserted_titles WHERE type IN ('movie','show','season','episode')
  ));
 END IF;
 RETURN NULL;
END $$;
DROP TRIGGER xtream_catalog_item_id ON catalog_titles;
CREATE TRIGGER xtream_catalog_item_id AFTER INSERT ON catalog_titles
 REFERENCING NEW TABLE AS inserted_titles FOR EACH STATEMENT EXECUTE FUNCTION xtream_catalog_item_id();
`)
}

// A summary chunk writes titles individually to preserve metadata and
// identity handling. Defer its ID allocation until those writes finish.
func allocateChunkXtreamIDs(ctx context.Context, tx *sql.Tx, keys []int64) error {
	_, err := tx.ExecContext(ctx, `SELECT catalog_allocate_xtream_items(ARRAY(
 SELECT t.key FROM unnest(?::bigint[]) WITH ORDINALITY AS k(key,position)
 JOIN catalog_titles t USING (key)
 WHERE t.type IN ('movie','show','season','episode') ORDER BY k.position
))`, keys)
	return err
}

// SeedXtreamIDs restores protocol identities after a bulk fixture load that
// suspended catalogue triggers.
func (c *Catalog) SeedXtreamIDs(ctx context.Context) error {
	_, err := c.db.ExecContext(ctx, compactids.SeedXtreamSQL("item", xtreamCatalogRefs))
	return err
}
