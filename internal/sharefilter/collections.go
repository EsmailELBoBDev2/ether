package sharefilter

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/store"
)

// OwnerCollectionsAvailable allows the catalogue and safety service to run
// in binaries that omit the collections module.
func OwnerCollectionsAvailable(ctx context.Context, db *sql.DB) (bool, error) {
	var available bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM schema_migrations WHERE component='collections' AND version=3
	)`).Scan(&available)
	return available, err
}

// OwnerCollectionMatchSQL matches only shared members of collections
// created by the owner. keySQL is a trusted SQL expression for a movie or show.
//
// Restricted listings evaluate this once per candidate row (per episode
// and again for its series on an allLeaves page). On SQLite a correlated
// join lets the planner start from collections_specs and parse every owner
// collection's spec_json per row, or scan collections_members when its
// statistics predate the collections (an imported 5k-title list made each
// probe ~0.3 ms: 4 s for one restricted allLeaves page). SQLite instead
// builds the labelled members once per statement, an uncorrelated IN list
// with its own index, and each row is one lookup in it. COALESCE keeps the
// EXISTS result for a NULL key. PostgreSQL keeps the keyed EXISTS probe,
// which it plans from current statistics without a per-row JSON parse.
func OwnerCollectionMatchSQL(d store.Dialect, keySQL string, labels []string) (string, []any) {
	name := "json_extract(cs.spec_json, '$.name')"
	if d == store.Postgres {
		name = "(cs.spec_json::jsonb->>'name')"
	}
	match, args := collectionMatchSQL(d, name, labels)
	if d != store.Postgres {
		return "COALESCE((" + keySQL + ") IN (SELECT cm.key FROM collections_members cm WHERE cm.shared=1" +
			" AND cm.spec_id IN (SELECT cs.id FROM collections_specs cs WHERE cs.owner_user_id=0 AND cs.builtin=0 AND " +
			match + ")),0)", args
	}
	return `EXISTS (
		SELECT 1 FROM collections_members cm JOIN collections_specs cs ON cs.id=cm.spec_id
		WHERE cm.key=` + keySQL + ` AND cm.shared=1
		AND cs.owner_user_id=0 AND cs.builtin=0 AND ` + match + " LIMIT 1 OFFSET 0)", args
}

// OwnerCollectionProbeSQL is OwnerCollectionMatchSQL for a bounded set of
// keys, such as one page of titles: each key is one lookup in the member
// key index, against the owner collections the labels name (an
// uncorrelated list, read once per statement). Its cost follows the page,
// not the size of the named collections, which the IN list of
// OwnerCollectionMatchSQL reads in full.
//
// The unary + keeps cm.spec_id out of index selection, so the primary key
// (spec_id, pos) cannot drive the probe through every member of the named
// collections; the member key index (collections_member_lookup) is the
// only index left. No INDEXED BY: that is a prepare error when the index
// is missing, and a share verdict must not depend on another component's
// index existing (an error denies the title).
func OwnerCollectionProbeSQL(d store.Dialect, keySQL string, labels []string) (string, []any) {
	if d == store.Postgres {
		return OwnerCollectionMatchSQL(d, keySQL, labels)
	}
	match, args := collectionMatchSQL(d, "json_extract(cs.spec_json, '$.name')", labels)
	return "EXISTS (SELECT 1 FROM collections_members cm WHERE cm.key=(" + keySQL +
		") AND cm.shared=1 AND +cm.spec_id IN (SELECT cs.id FROM collections_specs cs WHERE cs.owner_user_id=0 AND cs.builtin=0 AND " +
		match + ") LIMIT 1 OFFSET 0)", args
}

func collectionMatchSQL(d store.Dialect, name string, labels []string) (string, []any) {
	folded := make([]string, len(labels))
	for i, label := range labels {
		folded[i] = strings.ToLower(strings.TrimSpace(label))
	}
	return store.FoldInSQL(d, "TRIM("+name+")", folded)
}

// CollectionLabelPredicateSQL preserves matching against TMDB collection names
// and adds owner collection membership when keySQL is available.
func CollectionLabelPredicateSQL(d store.Dialect, name, keySQL string, labels []string, deny bool, tagKeys ...string) (string, []any) {
	return collectionLabelPredicateSQL(d, name, keySQL, labels, deny, OwnerCollectionMatchSQL, tagKeys...)
}

// CollectionLabelProbeSQL is CollectionLabelPredicateSQL for a bounded set
// of rows: owner collection membership is probed per key
// (OwnerCollectionProbeSQL).
func CollectionLabelProbeSQL(d store.Dialect, name, keySQL string, labels []string, deny bool, tagKeys ...string) (string, []any) {
	return collectionLabelPredicateSQL(d, name, keySQL, labels, deny, OwnerCollectionProbeSQL, tagKeys...)
}

func collectionLabelPredicateSQL(d store.Dialect, name, keySQL string, labels []string, deny bool, owner func(store.Dialect, string, []string) (string, []any), tagKeys ...string) (string, []any) {
	match, args := collectionMatchSQL(d, name, labels)
	fallback := "TRIM(" + name + ")=''"
	var tagMatch string
	var tagArgs []any
	if len(tagKeys) > 0 {
		tagMatch, tagArgs = OwnerTagMatchSQL(tagKeys, labels)
		if !deny {
			inUse, bind := OwnerTagMatchSQL(nil, labels)
			fallback = "(" + fallback + " AND NOT " + inUse + ")"
			args = append(args, bind...)
		}
	}
	if deny {
		match = "NOT (" + match + ")"
	}
	predicate := "(" + match + " OR " + fallback + ")"
	if tagMatch != "" {
		predicate = joinLabelPredicate(predicate, tagMatch, deny)
		args = append(args, tagArgs...)
	}
	if keySQL != "" {
		ownerMatch, ownerArgs := owner(d, keySQL, labels)
		predicate = joinLabelPredicate(predicate, ownerMatch, deny)
		args = append(args, ownerArgs...)
	}
	return predicate, args
}

func joinLabelPredicate(predicate, match string, deny bool) string {
	if deny {
		return "(" + predicate + " AND NOT " + match + ")"
	}
	return "(" + predicate + " OR " + match + ")"
}

// OwnerTagMatchSQL probes the owner-tag index. With no key expressions it
// reports whether any of the labels is in use as a tag: one seek per label
// into catalog_owner_tags_value (tag,key), ordered by that index, so no
// planner reads the tags in table order looking for a label nobody uses.
func OwnerTagMatchSQL(keys []string, labels []string) (string, []any) {
	var args []any
	for _, label := range labels {
		args = append(args, strings.ToLower(strings.TrimSpace(label)))
	}
	if len(keys) == 0 {
		probes := make([]string, len(labels))
		for i := range labels {
			probes[i] = "EXISTS (SELECT 1 FROM catalog_owner_tags ot WHERE ot.tag=? ORDER BY ot.tag,ot.key LIMIT 1 OFFSET 0)"
		}
		return "(" + strings.Join(probes, " OR ") + ")", args
	}
	where := "ot.tag IN (?" + strings.Repeat(",?", len(labels)-1) + ") AND ot.key IN (" + strings.Join(keys, ",") + ")"
	return "EXISTS (SELECT 1 FROM catalog_owner_tags ot WHERE " + where + " LIMIT 1 OFFSET 0)", args
}
