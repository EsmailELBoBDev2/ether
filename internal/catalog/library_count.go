package catalog

import (
	"context"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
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
	if store.DialectOf(c.db) == store.SQLite && f.Type == core.TypeMovie &&
		f.ManualLibraryID != 0 && f.MaxContentRating != "" && len(f.IncludeCollectionNames) == 1 &&
		f.CollectionMembers == 0 && f.IncludeKeys == nil && c.browseIndexHint(f) == "" {
		if label := strings.ToLower(strings.TrimSpace(f.IncludeCollectionNames[0])); label != "" {
			return c.countLabelledLibraryMovies(ctx, f, label, cfg, now)
		}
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

// countLabelledLibraryMovies builds the allow label's tag keys once. A cold
// view count otherwise runs the correlated tag predicate for every movie that
// passes its rating cap. The set includes tags outside this library because
// any use of the tag disables the unnamed-title fallback.
func (c *Catalog) countLabelledLibraryMovies(ctx context.Context, f core.Filter, label string, cfg config.Catalog, now int64) (int, error) {
	f.IncludeCollectionNames = nil
	conditions, args, err := c.browseConditions(ctx, f, false, browseAllTiers, cfg, now, false, false, nil)
	if err != nil {
		return 0, err
	}
	ownerKey := ""
	if c.ownerCollectionLabels {
		ownerKey = "CASE WHEN t.show_key<>0 THEN t.show_key ELSE t.key END"
	}
	// Suppress the helper's blank-name fallback here. The tag set controls
	// that fallback below. Keep the shared name and owner collection match.
	match, matchArgs := sharefilter.CollectionLabelPredicateSQL(store.SQLite,
		"NULLIF(TRIM(t.collection_name),'')", ownerKey, []string{label}, false)
	query := `WITH library_count_label_tags AS MATERIALIZED (
		SELECT key FROM catalog_owner_tags WHERE tag=?
	)
	SELECT COUNT(*) FROM catalog_titles t` + c.indexedBy(keysetIndex) + ` WHERE ` + strings.Join(conditions, " AND ") + `
	AND (t.key IN library_count_label_tags OR t.show_key IN library_count_label_tags
		OR (TRIM(t.collection_name)='' AND NOT EXISTS (SELECT 1 FROM library_count_label_tags))
		OR ` + match + `)`
	bind := append([]any{label}, args...)
	bind = append(bind, matchArgs...)
	var count int
	err = store.ScanRead(ctx, c.metadataReader(ctx), query, bind, &count)
	return count, err
}
