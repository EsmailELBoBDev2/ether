package catalog

import (
	"context"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/sharefilter"
	"github.com/braedonsaunders/ether/internal/store"
)

// CountLibraryBrowse uses the same admission predicates as a library page.
// Use a tally when its dimensions cover the filter, otherwise count through
// the source membership or the catalogue's type/release index.
func (c *Catalog) CountLibraryBrowse(ctx context.Context, f core.Filter) (int, error) {
	if f.IncludeKeys != nil && len(f.IncludeKeys) == 0 {
		return 0, nil
	}
	cfg, now := c.config(), c.now().Unix()
	c.trackBrowseGate(ctx, f, now)
	if (f.Type == core.TypeMovie || f.Type == core.TypeShow) &&
		f.MaxContentRating != "" &&
		(len(f.IncludeCollectionNames) > 0 || len(f.ExcludeCollectionNames) > 0) &&
		f.CollectionMembers == 0 && f.IncludeKeys == nil && c.browseIndexHint(f) == "" {
		return c.countLabelledLibrary(ctx, f, cfg, now)
	}
	conditions, args, err := c.browseConditions(ctx, f, false, browseAllTiers, cfg, now, false, f.IncludeKeys != nil, nil)
	if err != nil {
		return 0, err
	}
	where := strings.Join(conditions, " AND ")
	if total, exact, err := c.tallyTotal(ctx, f, where, args); err != nil || exact {
		return total, err
	}

	from, scoped, sourceArgs := c.collectionBrowseScope(f)
	if len(sourceArgs) > 0 {
		conditions, args, err = c.browseConditions(ctx, scoped, false, browseAllTiers, cfg, now, false, scoped.IncludeKeys != nil, nil)
		if err != nil {
			return 0, err
		}
		where = strings.Join(conditions, " AND ")
	} else if from == "catalog_titles t" && f.IncludeKeys == nil {
		from += c.indexedBy(keysetIndex)
	}
	var count int
	err = store.ScanRead(ctx, c.metadataReader(ctx), "SELECT COUNT(*) FROM "+from+" WHERE "+where, append(sourceArgs, args...), &count)
	return count, err
}

// countLabelledLibrary reads the live label grants and the admitted titles in
// one statement. A share change therefore needs no count invalidation, and the
// allow fallback and matching keys always see the same tag snapshot.
func (c *Catalog) countLabelledLibrary(ctx context.Context, f core.Filter, cfg config.Catalog, now int64) (int, error) {
	dialect := store.DialectOf(c.db)
	allowLabels, denyLabels := f.IncludeCollectionNames, f.ExcludeCollectionNames
	f.IncludeCollectionNames, f.ExcludeCollectionNames = nil, nil
	conditions, args, err := c.browseConditions(ctx, f, false, browseAllTiers, cfg, now, false, false, nil)
	if err != nil {
		return 0, err
	}

	var ctes []string
	var bind []any
	from := "catalog_titles t" + c.indexedBy(keysetIndex)
	for _, part := range []struct {
		labels []string
		deny   bool
	}{{allowLabels, false}, {denyLabels, true}} {
		if len(part.labels) == 0 {
			continue
		}
		label := c.libraryCountLabels(dialect, part.labels, part.deny)
		ctes = append(ctes, label.CTEs)
		bind = append(bind, label.CTEArgs...)
		if !part.deny && f.Type == core.TypeMovie {
			// Seek sparse grants by key and run the complete browse policy
			// only on the union of those grants and the stored name matches.
			names, nameArgs := movieLibraryCountNames(dialect, f, conditions, part.labels, label.TagKeys)
			ctes = append(ctes, movieLibraryCountCandidates(dialect, label, names))
			bind = append(bind, nameArgs...)
			if dialect == store.Postgres {
				from = `library_count_candidates candidate
					CROSS JOIN LATERAL (SELECT * FROM catalog_titles WHERE key=candidate.key OFFSET 0) t`
			} else {
				from = `library_count_candidates candidate
					CROSS JOIN catalog_titles t NOT INDEXED ON t.key=candidate.key`
			}
			continue
		}
		from += label.Joins
		conditions = append(conditions, label.Predicate)
		args = append(args, label.PredicateArgs...)
	}
	query := "WITH " + strings.Join(ctes, ", ") + " SELECT COUNT(*) FROM " + from + " WHERE " + strings.Join(conditions, " AND ")
	var count int
	err = store.ScanRead(ctx, c.metadataReader(ctx), query, append(bind, args...), &count)
	return count, err
}

func (c *Catalog) libraryCountLabels(dialect store.Dialect, labels []string, deny bool) sharefilter.PostgresBrowseLabels {
	if dialect == store.Postgres {
		return sharefilter.PostgresBrowseLabelSQL(labels, deny, c.ownerCollectionLabels)
	}
	prefix := "library_count_allow"
	if deny {
		prefix = "library_count_deny"
	}
	tags := prefix + "_tags"
	label := sharefilter.PostgresBrowseLabels{
		CTEs:    tags + " AS MATERIALIZED (SELECT DISTINCT key FROM catalog_owner_tags WHERE tag IN (" + placeholders(len(labels)) + "))",
		TagKeys: tags,
	}
	folded := foldedLibraryCountLabels(labels)
	for _, name := range folded {
		label.CTEArgs = append(label.CTEArgs, name)
	}
	tagMatch := "(t.key IN " + tags + " OR t.show_key IN " + tags + ")"
	memberMatch := ""
	if c.ownerCollectionLabels {
		label.MemberKeys = prefix + "_members"
		match, args := store.FoldInSQL(dialect, "TRIM(json_extract(cs.spec_json, '$.name'))", folded)
		label.CTEs += ", " + label.MemberKeys + ` AS MATERIALIZED (
			SELECT DISTINCT cm.key FROM collections_members cm WHERE cm.shared=1 AND cm.spec_id IN (
				SELECT cs.id FROM collections_specs cs WHERE cs.owner_user_id=0 AND cs.builtin=0 AND ` + match + `
			))`
		label.CTEArgs = append(label.CTEArgs, args...)
		memberMatch = "(CASE WHEN t.show_key<>0 THEN t.show_key ELSE t.key END) IN " + label.MemberKeys
	}
	nameMatch, args := store.FoldInSQL(dialect, "TRIM(t.collection_name)", folded)
	label.PredicateArgs = args
	if deny {
		label.Predicate = "(NOT (" + nameMatch + ") OR TRIM(t.collection_name)='') AND NOT " + tagMatch
		if memberMatch != "" {
			label.Predicate += " AND NOT (" + memberMatch + ")"
		}
	} else {
		label.Predicate = "(" + nameMatch + " OR (TRIM(t.collection_name)='' AND NOT EXISTS (SELECT 1 FROM " + tags + ")) OR " + tagMatch
		if memberMatch != "" {
			label.Predicate += " OR " + memberMatch
		}
		label.Predicate += ")"
	}
	return label
}

func foldedLibraryCountLabels(labels []string) []string {
	folded := make([]string, len(labels))
	for i, label := range labels {
		folded[i] = strings.ToLower(strings.TrimSpace(label))
	}
	return folded
}

func movieLibraryCountNames(dialect store.Dialect, f core.Filter, conditions, labels []string, tags string) (string, []any) {
	folded := foldedLibraryCountLabels(labels)
	// The existing PostgreSQL name index covers adult=0 and known releases.
	// Only use those bounds when the compiled browse policy already requires
	// them. Pins, search and owned sources may admit other releases.
	if dialect == store.Postgres && slices.Contains(conditions, "t.adult=0") &&
		(slices.Contains(conditions, "(t.release_known=1 AND (t.released_ts<=? OR (t.type='movie' AND ?<>0)))") ||
			slices.Contains(conditions, "t.release_known=1 AND t.released_ts<=?")) {
		values := strings.Repeat("(CAST(? AS TEXT)),", len(labels)-1) + "(CAST(? AS TEXT))"
		names := "SELECT name FROM (VALUES " + values + ") labels(name) UNION SELECT '' WHERE NOT EXISTS (SELECT 1 FROM " + tags + ")"
		args := make([]any, len(folded))
		for i, value := range folded {
			args[i] = value
		}
		return `SELECT named.key FROM (` + names + `) names
			CROSS JOIN LATERAL (
				SELECT t.key FROM catalog_titles t WHERE t.type='movie' AND t.adult=0 AND t.release_known=1
				AND LOWER(BTRIM(t.collection_name))=names.name OFFSET 0
			) named`, args
	}
	// SQLite has no stored-name lookup. Bound that walk by the same rating
	// cap as the browse predicate before folding names. PostgreSQL uses
	// this shape for policies that can admit rows outside its name index.
	match, args := store.FoldInSQL(dialect, "TRIM(t.collection_name)", folded)
	bounds := "t.type='movie' AND t.content_rating_rank>0 AND t.content_rating_rank<=?"
	if slices.Contains(conditions, browsableTitlePredicate) {
		bounds += " AND t.browsable=1"
	}
	return `SELECT t.key FROM catalog_titles t WHERE ` + bounds +
			" AND (" + match + " OR (NOT EXISTS (SELECT 1 FROM " + tags + ") AND TRIM(t.collection_name)=''))",
		append([]any{int(contentrating.EnforceLevelOf(f.MaxContentRating))}, args...)
}

func movieLibraryCountCandidates(dialect store.Dialect, label sharefilter.PostgresBrowseLabels, names string) string {
	// A tag can match either key, including a tag on show_key=0. A collection
	// grant uses show_key only when it is nonzero. UNION counts overlaps once.
	inherited := "SELECT key FROM " + label.TagKeys
	grants := inherited
	if label.MemberKeys != "" {
		inherited += " UNION SELECT key FROM " + label.MemberKeys + " WHERE key<>0"
		grants += " UNION " + movieLibraryCountGrantKeys(dialect, "SELECT key FROM "+label.MemberKeys, "t.key=g.key AND t.show_key=0")
	}
	grants += " UNION " + movieLibraryCountGrantKeys(dialect, inherited, "t.show_key=g.key")
	return "library_count_candidates AS MATERIALIZED (" + names + " UNION " + grants + ")"
}

func movieLibraryCountGrantKeys(dialect store.Dialect, keys, match string) string {
	grants := "(" + keys + ") g"
	if dialect == store.Postgres {
		return `SELECT hit.key FROM ` + grants + `
			CROSS JOIN LATERAL (SELECT t.key FROM catalog_titles t WHERE t.type='movie' AND ` + match + ` OFFSET 0) hit`
	}
	return `SELECT t.key FROM ` + grants + ` CROSS JOIN catalog_titles t ON t.type='movie' AND ` + match
}
