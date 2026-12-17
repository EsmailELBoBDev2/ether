package app

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/localmedia/scan"
	"github.com/braedonsaunders/ether/internal/store"
)

// Narrow a parent mapping to the subtree actually being scanned. An approved
// mount pair can also supply paths via local links.
func (a *App) localArrRootMappings(ctx context.Context, root string, row config.ArrIntegration, links scan.LinkPaths) ([]ArrPathMapping, []string) {
	var mappings []ArrPathMapping
	var prefixes []string
	for _, m := range a.arrPathMappings(ctx, row) {
		local := filepath.Clean(m.EtherRoot)
		rel, child := canonicalFolderRel(local, root)
		_, parent := canonicalFolderRel(root, local)
		if !child && !parent {
			local, resolvedRoot := canonicalFolder(local), canonicalFolder(root)
			rel, child = canonicalFolderRel(local, resolvedRoot)
			_, parent = canonicalFolderRel(resolvedRoot, local)
		}
		if !child && !parent {
			continue
		}
		mappings = append(mappings, m)
		prefix := m.ArrRoot
		if child && rel != "" {
			prefix = strings.TrimSuffix(prefix, "/") + "/" + rel
		}
		prefixes = append(prefixes, prefix)
	}
	if len(mappings) != 0 && links.Translate != nil {
		for _, pair := range row.MountPairs {
			if slices.Contains(links.Mounts, pair.EtherPath) {
				prefixes = append(prefixes, pair.ArrPath)
			}
		}
	}
	return mappings, prefixes
}

func (a *App) visitLocalArrTitles(ctx context.Context, source, url string, prefixes []string, visit func(int64, string) error) error {
	folder := catalog.ArrTitleFolderSQL(store.DialectOf(a.db))
	// Legacy records can have only file paths. Their translated paths still
	// have to pass the same root check as any other title.
	conditions := []string{folder + " IS NULL", folder + "=''"}
	var scope []any
	escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	seen := map[string]bool{}
	for _, prefix := range prefixes {
		prefix = strings.ToLower(normalizeArrPath(prefix))
		conditions = append(conditions, folder+" LIKE ? ESCAPE '!'")
		scope = append(scope, escape.Replace(strings.TrimSuffix(prefix, "/")+"/")+"%")
		// The local root can start inside a series folder, e.g. at a season.
		for p := prefix; p != "" && p != "/" && !seen[p]; {
			seen[p] = true
			conditions = append(conditions, folder+"=?")
			scope = append(scope, p)
			i := strings.LastIndexByte(p, '/')
			if i <= 0 {
				break
			}
			p = p[:i]
		}
	}
	type title struct {
		id, key int64
		data    string
	}
	const batchSize = 16
	var after int64 = -1
	for {
		batch, err := func() ([]title, error) {
			args := append([]any{source, url, after}, scope...)
			rows, err := a.db.QueryContext(ctx, `SELECT arr_id,key,data FROM arr_titles
				WHERE source_id=? AND arr_url=? AND arr_id>? AND (`+strings.Join(conditions, " OR ")+`)
				ORDER BY arr_id LIMIT 16`, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			batch := make([]title, 0, batchSize)
			for rows.Next() {
				var t title
				if err := rows.Scan(&t.id, &t.key, &t.data); err != nil {
					return nil, err
				}
				batch = append(batch, t)
			}
			return batch, rows.Err()
		}()
		if err != nil {
			return err
		}
		for _, t := range batch {
			if err := visit(t.key, t.data); err != nil {
				return err
			}
			after = t.id
		}
		if len(batch) < batchSize {
			return nil
		}
	}
}
