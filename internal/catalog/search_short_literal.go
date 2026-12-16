package catalog

import (
	"database/sql/driver"
	"encoding/hex"
	"strings"
	"unicode"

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
	store.RegisterAfter("catalog_short_literal", "catalog", "search_unicode")
	store.Register("catalog_short_literal", 1, "SELECT 1;")
	store.RegisterDialect("catalog_short_literal", 1, store.SQLite, `
CREATE VIRTUAL TABLE catalog_title_short_fts USING fts5(title, original_title, tokenize='trigram');
CREATE VIRTUAL TABLE catalog_alt_short_fts USING fts5(title, tokenize='trigram');
INSERT INTO catalog_title_short_fts(rowid,title,original_title)
 SELECT key,ether_literal_search_key(title),ether_literal_search_key(original_title) FROM catalog_titles;
INSERT INTO catalog_alt_short_fts(rowid,title)
 SELECT rowid,ether_literal_search_key(title) FROM catalog_alt_titles;
CREATE TRIGGER catalog_title_short_insert AFTER INSERT ON catalog_titles BEGIN
 INSERT OR REPLACE INTO catalog_title_short_fts(rowid,title,original_title) VALUES(new.key,ether_literal_search_key(new.title),ether_literal_search_key(new.original_title));
END;
CREATE TRIGGER catalog_title_short_delete AFTER DELETE ON catalog_titles BEGIN
 DELETE FROM catalog_title_short_fts WHERE rowid=old.key;
END;
CREATE TRIGGER catalog_title_short_update AFTER UPDATE OF key,title,original_title ON catalog_titles
WHEN new.key<>old.key OR new.title<>old.title OR new.original_title<>old.original_title BEGIN
 DELETE FROM catalog_title_short_fts WHERE rowid=old.key;
 INSERT OR REPLACE INTO catalog_title_short_fts(rowid,title,original_title) VALUES(new.key,ether_literal_search_key(new.title),ether_literal_search_key(new.original_title));
END;
CREATE TRIGGER catalog_alt_short_insert AFTER INSERT ON catalog_alt_titles BEGIN
 INSERT OR REPLACE INTO catalog_alt_short_fts(rowid,title) VALUES(new.rowid,ether_literal_search_key(new.title));
END;
CREATE TRIGGER catalog_alt_short_delete AFTER DELETE ON catalog_alt_titles BEGIN
 DELETE FROM catalog_alt_short_fts WHERE rowid=old.rowid;
END;
CREATE TRIGGER catalog_alt_short_update AFTER UPDATE ON catalog_alt_titles
WHEN new.rowid<>old.rowid OR new.title<>old.title BEGIN
 DELETE FROM catalog_alt_short_fts WHERE rowid=old.rowid;
 INSERT OR REPLACE INTO catalog_alt_short_fts(rowid,title) VALUES(new.rowid,ether_literal_search_key(new.title));
END;`)
	store.RegisterDialect("catalog_short_literal", 1, store.Postgres, `
CREATE FUNCTION ether_literal_prefix_grams(text) RETURNS tsvector
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT to_tsvector('simple', COALESCE(string_agg(
  'a' || ether_search_key(substr(folded, i, 1)) || ' b' || ether_search_key(substr(folded, i, 2)), ' '), ''))
 FROM (SELECT ether_search_lower($1) AS folded) name
 CROSS JOIN LATERAL generate_series(1, char_length(folded)) AS n(i)
$$;
CREATE INDEX catalog_title_short_search ON catalog_titles USING gin(ether_literal_prefix_grams(title), ether_literal_prefix_grams(original_title));
CREATE INDEX catalog_alt_short_search ON catalog_alt_titles USING gin(ether_literal_prefix_grams(title));`)
}

func sqliteShortLiteralMatch(alias, term string) (string, []any) {
	key := literalSearchKey(term)
	return alias + `key IN (
		SELECT rowid FROM catalog_title_short_fts WHERE catalog_title_short_fts MATCH ?
		UNION SELECT a.key FROM catalog_alt_short_fts f JOIN catalog_alt_titles a ON a.rowid=f.rowid WHERE catalog_alt_short_fts MATCH ?)`,
		[]any{key, key}
}

// An unanchored pg_trgm LIKE pattern needs three consecutive word
// characters. A folded hex pattern can use any three encoded digits.
func postgresLiteralTrigram(term string, folded bool) bool {
	if folded && !store.IsASCII(term) {
		return postgresTitleHasTrigrams(term, true)
	}
	run := 0
	for _, r := range term {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			run = 0
			continue
		}
		run++
		if run >= 3 {
			return true
		}
	}
	return false
}

// PostgreSQL's native GIN index supplies a one- or two-character anchor even
// without pg_trgm. Recheck the original needle with the route's usual case
// and substring rules, since an anchor alone can match a longer title term.
func postgresShortLiteralMatch(alias, term string, folded bool) (string, []any) {
	runes := []rune(strings.ToLower(term))
	anchor, prefix := string(runes[:min(2, len(runes))]), "b"
	if len(runes) == 1 {
		prefix = "a"
	}
	key := prefix + hex.EncodeToString([]byte(anchor))
	primary, alt, primaryArgs, altArgs := postgresTitlePredicates("", term, folded)
	primarySQL := `SELECT key FROM catalog_titles WHERE
		(ether_literal_prefix_grams(title) @@ to_tsquery('simple', ?) OR ether_literal_prefix_grams(original_title) @@ to_tsquery('simple', ?)) AND ` + primary
	alternateSQL := `SELECT a.key FROM catalog_alt_titles a WHERE ether_literal_prefix_grams(a.title) @@ to_tsquery('simple', ?) AND ` + alt
	args := append([]any{key, key}, primaryArgs...)
	args = append(args, key)
	args = append(args, altArgs...)
	return alias + `key IN (` + primarySQL + ` UNION ` + alternateSQL + `)`, args
}
