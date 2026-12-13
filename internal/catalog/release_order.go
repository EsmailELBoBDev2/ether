package catalog

import "github.com/braedonsaunders/ether/internal/store"

func init() {
	// SQLite indexes can place NULL last at read time. PostgreSQL needs the
	// NULL placement specified in the index for the requested direction.
	store.Register("catalog_release_order", 1, `
CREATE INDEX IF NOT EXISTS catalog_release_order_type_asc ON catalog_titles(type, NULLIF(released_ts,0) ASC, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_type_desc ON catalog_titles(type, NULLIF(released_ts,0) DESC, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_all_asc ON catalog_titles(NULLIF(released_ts,0) ASC, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_all_desc ON catalog_titles(NULLIF(released_ts,0) DESC, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_seek_type_asc ON catalog_titles(type,released_ts ASC,key ASC);`)
	store.RegisterDialect("catalog_release_order", 1, store.Postgres, `
CREATE INDEX IF NOT EXISTS catalog_release_order_type_asc ON catalog_titles(type, (NULLIF(released_ts,0)) ASC NULLS LAST, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_type_desc ON catalog_titles(type, (NULLIF(released_ts,0)) DESC NULLS LAST, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_all_asc ON catalog_titles((NULLIF(released_ts,0)) ASC NULLS LAST, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_order_all_desc ON catalog_titles((NULLIF(released_ts,0)) DESC NULLS LAST, key ASC);
CREATE INDEX IF NOT EXISTS catalog_release_seek_type_asc ON catalog_titles(type,released_ts ASC,key ASC);`)
}
