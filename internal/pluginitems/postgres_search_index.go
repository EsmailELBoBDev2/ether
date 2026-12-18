package pluginitems

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/store"
	"golang.org/x/text/unicode/norm"
)

const postgresPeopleIndex = "plugin_item_fields_person_unicode_trgm"
const postgresUnicodeSearchMigrationVersion = 70
const postgresPeopleIndexDefinition = `USING gin (ether_search_key(v_fold) %1$s) WHERE v_int>0 AND v_text<>''`

func init() {
	store.RegisterAfter("pluginitems", "search_unicode")
	store.RegisterLocalColumn("plugin_items", "title_fold")
	store.Register("pluginitems", postgresUnicodeSearchMigrationVersion, `SELECT 1;`)
	// The search schema may already exist under version 69 on prerelease databases.
	store.RegisterDialect("pluginitems", postgresUnicodeSearchMigrationVersion, store.Postgres, `
ALTER TABLE plugin_items ADD COLUMN IF NOT EXISTS title_fold TEXT COLLATE "C";
CREATE OR REPLACE FUNCTION plugin_item_search_title() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.title_fold := ether_search_lower(normalize(NEW.title,NFC));
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS plugin_item_search_title ON plugin_items;
CREATE TRIGGER plugin_item_search_title BEFORE INSERT OR UPDATE OF title ON plugin_items
 FOR EACH ROW EXECUTE FUNCTION plugin_item_search_title();
CREATE OR REPLACE FUNCTION plugin_search_vector(text,tsvector) RETURNS tsvector
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
 SELECT CASE WHEN $2=''::tsvector THEN native ELSE native || ts_delete($2,tsvector_to_array(native)) END
 FROM (SELECT to_tsvector('simple',normalize($1,NFC)) AS native) v
$$;`+numericFacetPostgresScopedItemUpdate()+
		store.PostgresEmptyTrigramIndexDDL("plugin_item_fields", postgresPeopleIndex, postgresPeopleIndexDefinition))
}

const postgresSearchDocument = `setweight(plugin_search_vector(?,CAST(? AS tsvector)),'A') ||
	setweight(plugin_search_vector(?,CAST(? AS tsvector)),'B') ||
	setweight(plugin_search_vector(?,CAST(? AS tsvector)),'C')`

// The native parser supplies its usual tokens and positions. Go supplies
// Unicode words the parser can omit or fail to fold under the C locale.
func postgresSearchDocumentArgs(title, fields, people string) []any {
	return []any{title, postgresUnicodeLexemes(title), fields, postgresUnicodeLexemes(fields), people, postgresUnicodeLexemes(people)}
}

func postgresUnicodeLexemes(value string) string {
	if store.IsASCII(value) {
		return ""
	}
	var out strings.Builder
	words := strings.FieldsFunc(norm.NFC.String(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i, word := range words {
		if store.IsASCII(word) {
			continue
		}
		word = strings.ToLower(word)
		if len(word) > 2046 {
			continue
		}
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteByte('\'')
		out.WriteString(word)
		out.WriteString("':")
		out.WriteString(strconv.Itoa(min(i+1, 16383)))
	}
	return out.String()
}

func (s *Service) runPostgresSearchUpgrade() {
	defer close(s.searchUpgradeDone)
	ctx := s.bgCtx
	for ctx.Err() == nil {
		ready, err := s.upgradePostgresSearch(ctx)
		if ready {
			return
		}
		if err != nil && ctx.Err() == nil {
			s.log.Warn("plugin search upgrade", "err", err)
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Service) upgradePostgresSearch(ctx context.Context) (bool, error) {
	valid, err := store.PostgresIndexValid(ctx, s.db, postgresPeopleIndex)
	if err != nil {
		return false, err
	}
	if !valid {
		ready, err := store.TryPostgresIndexBuild(ctx, s.db, func(conn *sql.Conn) error {
			opclass, err := store.PostgresTrigramClass(ctx, conn)
			if err != nil || opclass == "" {
				return err
			}
			return store.BuildPostgresIndex(ctx, conn, postgresPeopleIndex,
				`plugin_item_fields `+strings.ReplaceAll(postgresPeopleIndexDefinition, "%1$s", opclass))
		})
		if err != nil || !ready {
			return false, err
		}
	}
	return true, nil
}
