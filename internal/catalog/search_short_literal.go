package catalog

import (
	"database/sql/driver"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
	"modernc.org/sqlite"
)

// Encode whole bytes so even one ASCII letter has a trigram. A match starts
// on a byte boundary because x cannot occur in the hex digits.
func literalSearchKey(value string) string {
	const hex = "0123456789abcdef"
	var key strings.Builder
	key.Grow(len(value) * 3)
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		key.WriteByte('x')
		key.WriteByte(hex[b>>4])
		key.WriteByte(hex[b&15])
	}
	return key.String()
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("ether_literal_search_key", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		value, _ := args[0].(string)
		return literalSearchKey(value), nil
	})
	store.RegisterAfter("catalog_short_literal", "catalog")
	store.Register("catalog_short_literal", 1, "SELECT 1;")
	store.RegisterDialect("catalog_short_literal", 1, store.SQLite, `
CREATE VIRTUAL TABLE catalog_title_short_fts USING fts5(title, original_title, tokenize='trigram');
CREATE VIRTUAL TABLE catalog_alt_short_fts USING fts5(title, tokenize='trigram');
INSERT INTO catalog_title_short_fts(rowid,title,original_title)
 SELECT key,ether_literal_search_key(title),ether_literal_search_key(original_title) FROM catalog_titles;
INSERT INTO catalog_alt_short_fts(rowid,title)
 SELECT rowid,ether_literal_search_key(title) FROM catalog_alt_titles;
CREATE TRIGGER catalog_title_short_insert AFTER INSERT ON catalog_titles BEGIN
 INSERT INTO catalog_title_short_fts(rowid,title,original_title) VALUES(new.key,ether_literal_search_key(new.title),ether_literal_search_key(new.original_title));
END;
CREATE TRIGGER catalog_title_short_delete AFTER DELETE ON catalog_titles BEGIN
 DELETE FROM catalog_title_short_fts WHERE rowid=old.key;
END;
CREATE TRIGGER catalog_title_short_update AFTER UPDATE OF key,title,original_title ON catalog_titles
WHEN new.key<>old.key OR new.title<>old.title OR new.original_title<>old.original_title BEGIN
 DELETE FROM catalog_title_short_fts WHERE rowid=old.key;
 INSERT INTO catalog_title_short_fts(rowid,title,original_title) VALUES(new.key,ether_literal_search_key(new.title),ether_literal_search_key(new.original_title));
END;
CREATE TRIGGER catalog_alt_short_insert AFTER INSERT ON catalog_alt_titles BEGIN
 INSERT INTO catalog_alt_short_fts(rowid,title) VALUES(new.rowid,ether_literal_search_key(new.title));
END;
CREATE TRIGGER catalog_alt_short_delete AFTER DELETE ON catalog_alt_titles BEGIN
 DELETE FROM catalog_alt_short_fts WHERE rowid=old.rowid;
END;
CREATE TRIGGER catalog_alt_short_update AFTER UPDATE ON catalog_alt_titles
WHEN new.rowid<>old.rowid OR new.title<>old.title BEGIN
 DELETE FROM catalog_alt_short_fts WHERE rowid=old.rowid;
 INSERT INTO catalog_alt_short_fts(rowid,title) VALUES(new.rowid,ether_literal_search_key(new.title));
END;`)
}

func sqliteShortLiteralMatch(alias, term string) (string, []any) {
	key := literalSearchKey(term)
	return alias + `key IN (
		SELECT rowid FROM catalog_title_short_fts WHERE catalog_title_short_fts MATCH ?
		UNION SELECT a.key FROM catalog_alt_short_fts f JOIN catalog_alt_titles a ON a.rowid=f.rowid WHERE catalog_alt_short_fts MATCH ?)`,
		[]any{key, key}
}
