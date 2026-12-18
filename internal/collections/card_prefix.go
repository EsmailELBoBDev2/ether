package collections

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/responseexpiry"
	"github.com/braedonsaunders/ether/internal/store"
	"golang.org/x/text/cases"
)

const cardNameColumn = `ALTER TABLE collections_specs ADD COLUMN card_name_folded TEXT NOT NULL DEFAULT '';
DROP INDEX collections_card_name;`

func init() {
	for _, dialect := range []store.Dialect{store.SQLite, store.Postgres} {
		ddl := cardNameColumn +
			`CREATE INDEX collections_card_name ON collections_specs (` + cardNameOrder(dialect) + `,id)
			WHERE browse_mode<>0 AND owner_user_id=0;`
		store.RegisterDialect("collections", 33, dialect, ddl)
		apply := func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, ddl); err != nil {
				return err
			}
			return backfillFoldedCardNames(ctx, tx)
		}
		if dialect == store.Postgres {
			store.RegisterPostgresApply("collections", 33, apply)
		} else {
			store.RegisterSQLiteApply("collections", 33, apply)
		}
	}
}

var foldCardName = cases.Fold()

func foldedCardName(raw string) string {
	var doc struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return ""
	}
	return foldCardName.String(doc.Name)
}

func backfillFoldedCardNames(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,spec_json FROM collections_specs`)
	if err != nil {
		return err
	}
	type entry struct {
		id   int64
		name string
	}
	var names []entry
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		if folded := foldedCardName(raw); folded != "" {
			names = append(names, entry{id, folded})
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.ExecContext(ctx, `UPDATE collections_specs SET card_name_folded=? WHERE id=?`, name.name, name.id); err != nil {
			return err
		}
	}
	return nil
}

func cardNameOrder(dialect store.Dialect) string {
	if dialect == store.Postgres {
		return `card_name_folded COLLATE "C"`
	}
	return `card_name_folded COLLATE BINARY`
}

type cardNameCursor struct {
	name string
	id   int64
}

func (s *Service) collectionCardPrefixBatch(ctx context.Context, prefix string, limit int, after *cardNameCursor, admission string, admittedArgs []any) ([]core.RatingKey, *cardNameCursor, error) {
	name := cardNameOrder(store.DialectOf(s.db))
	seek := name + ">=?"
	args := []any{prefix}
	if upper := nextCollectionPrefix(prefix); upper != "" {
		seek += " AND " + name + "<?"
		args = append(args, upper)
	}
	if after != nil {
		seek += " AND (" + name + ",id)>(?,?)"
		args = append(args, after.name, after.id)
	}
	if admission != "" {
		seek += " AND (" + admission + ")"
		args = append(args, admittedArgs...)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT card_name_folded,id FROM collections_specs
		WHERE browse_mode<>0 AND owner_user_id=0 AND `+seek+` ORDER BY `+name+`,id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var keys []core.RatingKey
	var cursor cardNameCursor
	for rows.Next() {
		if err := rows.Scan(&cursor.name, &cursor.id); err != nil {
			return nil, nil, err
		}
		keys = append(keys, core.SmartKey(cursor.id))
	}
	return keys, &cursor, rows.Err()
}

// FindCollectionCardKeys returns the first batch of matching collection IDs.
func (s *Service) FindCollectionCardKeys(ctx context.Context, prefix string, limit int) ([]core.RatingKey, error) {
	if prefix == "" || limit <= 0 {
		return nil, nil
	}
	keys, _, err := s.collectionCardPrefixBatch(ctx, foldCardName.String(prefix), min(limit, core.MaxCollectionCards), nil, "", nil)
	return keys, err
}

// WithPluginCardPolicy installs the indexed plugin-library viewer predicate.
func WithPluginCardPolicy(policy func(context.Context, *core.User) (string, []any, error)) Option {
	return func(s *Service) { s.pluginCardPolicy = policy }
}

type cardMembershipPredicate interface {
	CollectionCardMemberExists(context.Context, core.Filter, int64) (string, []any, error)
	CollectionCardFacetExists(context.Context, core.Filter, string, string) (string, []any, error)
}

func (s *Service) cardPrefixAdmission(ctx context.Context, viewer *core.User) (string, []any, error) {
	source, ok := s.cat.(cardMembershipPredicate)
	if !ok {
		return "", nil, nil
	}
	d := store.DialectOf(s.db)
	doc := func(key string) string { return store.JSONText(d, "spec_json", key) }
	firstSource := "json_extract(spec_json,'$.sources[0].kind')"
	rule := func(key string) string { return "json_extract(spec_json,'$.rules[0]." + key + "')" }
	ruleString := "json_type(spec_json,'$.rules[0].value')='text'"
	count := func(key string) string { return "COALESCE(json_array_length(spec_json,'$." + key + "'),0)" }
	if d == store.Postgres {
		firstSource = "(CAST(spec_json AS json)->'sources'->0->>'kind')"
		rule = func(key string) string { return "(CAST(spec_json AS json)->'rules'->0->>'" + key + "')" }
		ruleString = "json_typeof(CAST(spec_json AS json)->'rules'->0->'value')='string'"
		count = func(key string) string {
			value := "CAST(spec_json AS json)->'" + key + "'"
			return "(CASE WHEN json_typeof(" + value + ")='array' THEN json_array_length(" + value + ") ELSE 0 END)"
		}
	}
	facet := "(COALESCE(CASE WHEN CAST(" + doc("localOnly") + " AS TEXT) IN ('true','1') AND " +
		doc("match") + "='all' AND " + doc("sort") + "='popularity' AND CAST(" + doc("sortDesc") + " AS TEXT) IN ('true','1') AND " +
		firstSource + "='catalog' AND " + count("sources") + "=1 AND " + count("rules") + "=1 AND " +
		count("exclude") + "=0 AND " + count("excludeKeys") + "=0 AND " + count("contentScope") + "=0 AND " +
		doc("rotate") + " IS NULL AND COALESCE(" + doc("releaseMode") + ",'') NOT IN ('mixed','upcoming') AND " +
		"browse_type<>'mixed' AND " + rule("field") + " IN ('genre','studio') AND " + rule("op") + " IN ('is','in') AND " +
		ruleString + " THEN 1 ELSE 0 END,0)=1)"
	predicates := []string{"COALESCE(" + firstSource + ",'') LIKE '" + etherRowPrefix + "%'"}
	var args []any
	if s.pluginCardPolicy == nil {
		predicates = append(predicates, "EXISTS (SELECT 1 FROM collections_plugin_members p WHERE p.spec_id=collections_specs.id)")
	} else {
		policy, bind, err := s.pluginCardPolicy(ctx, viewer)
		if err != nil {
			return "", nil, err
		}
		mode := "COALESCE(" + doc("releaseMode") + ",'')"
		days := "COALESCE(" + store.JSONInt(d, "spec_json", "lookaheadDays") + ",0)"
		predicates = append(predicates, `(build_hash<>'' AND EXISTS (
			SELECT 1 FROM collections_plugin_members p
			JOIN plugin_items i ON i.item_ref=p.item_ref
			JOIN collections_members cm ON cm.spec_id=p.spec_id AND cm.pos=p.pos
			LEFT JOIN state_watch w ON w.user_id=? AND w.rating_key=cm.key
			WHERE p.spec_id=collections_specs.id AND `+catalog.CollectionCardPersonalPredicate(d, "p.shared")+`
			AND (`+mode+` NOT IN ('mixed','upcoming') OR (
				(i.released>0 OR `+mode+`='mixed') AND i.released<=?+86400*`+days+` AND
				(`+mode+`<>'upcoming' OR i.released>?)))
			AND (`+policy+`)))`)
		now := s.now().Unix()
		args = append(args, viewer.ID, now, now)
		args = append(args, bind...)
	}

	for _, typ := range []core.MediaType{core.TypeMovie, core.TypeShow} {
		filter, fits, err := s.cardFilter(ctx, viewer, typ)
		if err != nil {
			return "", nil, err
		}
		if !fits {
			continue
		}
		filter.Group = nil
		member, bind, err := source.CollectionCardMemberExists(ctx, filter, viewer.ID)
		if err != nil {
			return "", nil, err
		}
		facetMember, facetArgs, err := source.CollectionCardFacetExists(ctx, filter, rule("field"), rule("value"))
		if err != nil {
			return "", nil, err
		}
		predicates = append(predicates, "(browse_type IN (?,'mixed') AND (("+facet+" AND "+facetMember+") OR (NOT "+facet+
			" AND build_hash<>'' AND "+member+")))")
		args = append(args, typ)
		args = append(args, facetArgs...)
		args = append(args, bind...)
	}
	return strings.Join(predicates, " OR "), args, nil
}

// FindCollectionCards returns ordered, viewer-visible Home cards. The cap
// applies to usable cards, so empty or invisible matches cannot take slots.
func (s *Service) FindCollectionCards(ctx context.Context, viewer *core.User, prefix string, limit int) ([]core.Collection, error) {
	if prefix == "" || limit <= 0 || viewer == nil || s.cardFilter == nil {
		return nil, nil
	}
	if _, ok := s.cat.(cardSampleSource); !ok {
		return nil, nil
	}
	prefix = foldCardName.String(prefix)
	limit = min(limit, core.MaxCollectionCards)
	ctx = core.WithCatalogViewer(ctx, viewer)
	admission, args, err := s.cardPrefixAdmission(ctx, viewer)
	if err != nil {
		responseexpiry.Note(ctx, s.now())
		return nil, err
	}
	var cards []core.Collection
	var after *cardNameCursor
	// The name index bounds each read. Member admission can reject any
	// number of names, so only admitted cards count toward the shelf limit.
	for len(cards) < limit {
		keys, next, err := s.collectionCardPrefixBatch(ctx, prefix, limit, after, admission, args)
		if err != nil {
			responseexpiry.Note(ctx, s.now())
			return nil, err
		}
		headers, err := s.CollectionCardHeaders(ctx, viewer, keys)
		if err != nil {
			responseexpiry.Note(ctx, s.now())
			return nil, err
		}
		for _, key := range keys {
			if card := headers[key]; card != nil {
				cards = append(cards, *card)
				if len(cards) == limit {
					return cards, nil
				}
			}
		}
		if len(keys) < limit {
			break
		}
		after = next
	}

	return cards, nil
}

// nextCollectionPrefix gives the exclusive upper bound of a prefix in byte order.
func nextCollectionPrefix(prefix string) string {
	for prefix != "" {
		last, size := utf8.DecodeLastRuneInString(prefix)
		prefix = prefix[:len(prefix)-size]
		if last < utf8.MaxRune {
			last++
			if last == 0xD800 {
				last = 0xE000
			}
			return prefix + string(last)
		}
	}
	return ""
}
