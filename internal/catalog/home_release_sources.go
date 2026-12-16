package catalog

import (
	"context"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "catalog_home_release_sources"
	const schema = "CREATE TABLE catalog_home_release_sources (key BIGINT PRIMARY KEY);"
	store.RegisterAfter(component, "catalog")
	store.Register(component, 1, schema+`
CREATE TRIGGER catalog_home_sources_revision AFTER INSERT ON catalog_home_release_sources
BEGIN UPDATE catalog_section_hub_revision SET generation=generation+1 WHERE media='movie'; END;`)
	store.RegisterDialect(component, 1, store.Postgres, schema+`
CREATE FUNCTION catalog_home_sources_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN UPDATE catalog_section_hub_revision SET generation=generation+1 WHERE media='movie'; RETURN NULL; END; $$;
CREATE TRIGGER catalog_home_sources_revision AFTER INSERT ON catalog_home_release_sources
FOR EACH ROW EXECUTE FUNCTION catalog_home_sources_revision();`)
}

func observedHomeReleaseSQL(key string) string {
	return "EXISTS (SELECT 1 FROM catalog_home_release_sources hs WHERE hs.key=" + key + " LIMIT 1 OFFSET 0)"
}

func (c *Catalog) observedHomeRelease(ctx context.Context, key core.RatingKey) bool {
	var found bool
	err := c.db.QueryRowContext(ctx, "SELECT "+observedHomeReleaseSQL("?"), key).Scan(&found)
	return err == nil && found
}
