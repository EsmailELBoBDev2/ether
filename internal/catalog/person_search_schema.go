package catalog

import (
	"database/sql/driver"

	"github.com/braedonsaunders/ether/internal/namematch"
	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

const sqlitePersonJoined = `substr(search_terms,1,instr(search_terms,' ')-1)`
const postgresPersonJoined = `(split_part(search_terms,' ',1) COLLATE "C")`
const postgresPersonLexemes = `array_to_tsvector(array_remove(string_to_array(search_terms,' '),''))`

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("catalog_person_index_text", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return namematch.Parse(args[0].(string)).IndexText(), nil
	})
	store.Register("catalog_bulk", 3, `
ALTER TABLE catalog_person_names ADD COLUMN search_terms TEXT
 GENERATED ALWAYS AS (catalog_person_index_text(name)) VIRTUAL;
CREATE INDEX catalog_person_names_search_joined ON catalog_person_names (`+sqlitePersonJoined+`, credits DESC, person_tmdb) WHERE credits>0;

DROP TRIGGER catalog_person_names_fts_insert;
DROP TRIGGER catalog_person_names_fts_delete;
DROP TRIGGER catalog_person_names_fts_update;
DROP TABLE catalog_person_names_fts;
CREATE VIRTUAL TABLE catalog_person_names_fts USING fts5(search_terms, content='catalog_person_names', content_rowid='person_tmdb',
 tokenize='unicode61 remove_diacritics 0', prefix='1 2 3', detail=none, columnsize=0);
INSERT INTO catalog_person_names_fts(catalog_person_names_fts) VALUES('rebuild');

CREATE TRIGGER catalog_person_names_fts_insert AFTER INSERT ON catalog_person_names WHEN NOT EXISTS (SELECT 1 FROM catalog_fts_bulk) BEGIN
 INSERT INTO catalog_person_names_fts(rowid, search_terms) VALUES (new.person_tmdb, new.search_terms);
END;
CREATE TRIGGER catalog_person_names_fts_delete AFTER DELETE ON catalog_person_names BEGIN
 INSERT INTO catalog_person_names_fts(catalog_person_names_fts, rowid, search_terms) VALUES ('delete', old.person_tmdb, old.search_terms);
END;
CREATE TRIGGER catalog_person_names_fts_update AFTER UPDATE OF name ON catalog_person_names WHEN old.name IS NOT new.name BEGIN
 INSERT INTO catalog_person_names_fts(catalog_person_names_fts, rowid, search_terms) VALUES ('delete', old.person_tmdb, old.search_terms);
 INSERT INTO catalog_person_names_fts(rowid, search_terms) VALUES (new.person_tmdb, new.search_terms);
END;`)
	store.RegisterDialect("catalog_bulk", 3, store.Postgres, namematch.PostgresIndexFunction()+`
ALTER TABLE catalog_person_names ADD COLUMN search_terms TEXT
 GENERATED ALWAYS AS (catalog_person_index_text(name)) STORED;
CREATE INDEX catalog_person_names_search_joined ON catalog_person_names (`+postgresPersonJoined+`, credits DESC, person_tmdb) WHERE credits>0;
CREATE INDEX catalog_person_names_search_tokens ON catalog_person_names USING gin ((`+postgresPersonLexemes+`)) WHERE credits>0;`)
}
