package catalog

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/viewerpolicy"
)

const (
	networkFacetProbeSize = 128
	networkScopeProbeSize = 256
)

// HomeNetworkPresence verifies all configured names and aliases in one
// statement. Bounded index windows drive the lookup. The visible-library
// predicates probe membership by key, including when a viewer has no matches.
func (c *Catalog) HomeNetworkPresence(ctx context.Context, filters []core.Filter, names []string, memo core.HomeNetworkMemo) (map[string]core.RatingKey, error) {
	if len(filters) == 0 || len(names) == 0 {
		return nil, nil
	}
	dialect := store.DialectOf(c.db)
	var aliases, facetQueries []string
	var args, facetArgs []any
	for _, name := range names {
		aliases = append(aliases, "(CAST(? AS TEXT))")
		args = append(args, name)
		keys, params := networkFacetKeys(dialect, name, networkFacetProbeSize)
		facetQueries = append(facetQueries, "SELECT CAST(? AS TEXT) AS alias,key FROM ("+keys+") facet_keys")
		facetArgs = append(facetArgs, name)
		facetArgs = append(facetArgs, params...)
	}
	args = append(args, facetArgs...)
	scopes, scopeArgs := networkScopeKeys(filters)
	args = append(args, scopeArgs...)
	var predicates []string
	var gateRevisions []uint64
	for _, filter := range filters {
		predicate, params, err := c.networkViewerWhere(ctx, filter)
		if err != nil {
			return nil, err
		}
		predicates = append(predicates, "("+predicate+")")
		args = append(args, params...)
		gateRevisions = append(gateRevisions, filter.GateRev)
	}
	query := "WITH aliases(alias) AS (VALUES " + strings.Join(aliases, ",") +
		"), candidates AS MATERIALIZED (" + strings.Join(facetQueries, " UNION ALL ")
	if len(scopes) > 0 {
		fold := "LOWER(s.studio)"
		if dialect == store.SQLite {
			fold = "COALESCE(s.studio_fold,unicode_lower(s.studio))"
		}
		query += " UNION ALL SELECT a.alias,m.key FROM (" + strings.Join(scopes, " UNION ALL ") +
			") m CROSS JOIN catalog_studios s CROSS JOIN aliases a WHERE s.key=m.key AND a.alias=" + fold
	}
	query += ") SELECT a.alias,COALESCE((SELECT t.key FROM candidates m CROSS JOIN catalog_titles t WHERE m.alias=a.alias" +
		" AND t.key=m.key AND (" + strings.Join(predicates, " OR ") + ") LIMIT 1),0) FROM aliases a"
	read := func() (map[string]core.RatingKey, error) {
		rows, err := c.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found := make(map[string]core.RatingKey, len(names))
		for rows.Next() {
			var name string
			var key core.RatingKey
			if err := rows.Scan(&name, &key); err != nil {
				return nil, err
			}
			if key != 0 {
				found[name] = key
			}
		}
		return found, rows.Err()
	}
	if memo == nil {
		return read()
	}
	epoch, err := reqmemo.Do(ctx, "home-network-policy-epoch", func() (int64, error) {
		return viewerpolicy.Read(ctx, c.db)
	})
	if err != nil {
		return read()
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%v:%q:%#v", c.WriteGeneration(), epoch, gateRevisions, query, args))
	return memo(string(key[:]), read)
}

func (c *Catalog) networkViewerWhere(ctx context.Context, filter core.Filter) (string, []any, error) {
	f := c.viewerPaging(ctx, normalizeConsoleFilter(filter))
	f.CatalogCandidates = false
	return c.browseWhereForCandidates(f, false, browseAllTiers, c.config(), c.now().Unix(), false, true)
}

func networkFacetKeys(dialect store.Dialect, name string, limit int) (string, []any) {
	if dialect == store.SQLite && !store.IsASCII(name) {
		// Bound the legacy unfolded stream before comparing the spelling.
		return "SELECT key FROM (SELECT key FROM catalog_studios WHERE studio_fold=? ORDER BY key LIMIT ?)" +
			" UNION ALL SELECT key FROM (SELECT key,studio FROM catalog_studios WHERE studio_fold IS NULL" +
			" AND studio GLOB '" + store.SQLiteNonASCIIGlob + "' ORDER BY studio_fold,key LIMIT ?) old_studios" +
			" WHERE unicode_lower(studio)=?", []any{name, limit, limit, name}
	}
	return "SELECT key FROM catalog_studios WHERE LOWER(studio)=? ORDER BY key LIMIT ?", []any{name, limit}
}

// A small custom library can supply a title even when it is outside the
// leading window of a large network. Each source is read through its key index.
func networkScopeKeys(filters []core.Filter) ([]string, []any) {
	var queries []string
	var args []any
	seen := make(map[string][]any)
	add := func(source string, id any) {
		if slices.Contains(seen[source], id) {
			return
		}
		seen[source] = append(seen[source], id)
		queries = append(queries, "SELECT key FROM (SELECT key FROM "+source+" ORDER BY key LIMIT ?) scoped_keys")
		args = append(args, id, networkScopeProbeSize)
	}
	for _, f := range filters {
		switch {
		case f.CollectionMembers != 0:
			add("collections_members WHERE spec_id=?", f.CollectionMembers)
		case arrLibrarySource(f) != "":
			add("arr_downloaded_titles WHERE source_id=? AND kind='show'", arrLibrarySource(f))
		}
		if hasRestrictedCatalogueSources(f.CatalogueSources) {
			for _, source := range f.CatalogueSources {
				add("libraries_catalogue_members WHERE source_id=?", core.CatalogueSourceStorageKey(source))
			}
		}
		if f.ManualLibraryID != 0 {
			add("catalog_titles WHERE manual_library=? AND manual_library>0", f.ManualLibraryID)
		}
	}
	return queries, args
}
