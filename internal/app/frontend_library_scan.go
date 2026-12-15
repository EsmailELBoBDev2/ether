package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/catalog"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/localmedia"
	"github.com/braedonsaunders/ether/internal/store"
)

const mediaScanPathLimit = 256

type mediaScanQueue struct {
	mu      sync.Mutex
	running bool
	full    bool
	paths   map[string]struct{}
}

// QueueScan shares one bounded worker across both MediaBrowser listeners.
func (a *App) QueueScan(full bool, paths []string) bool {
	q := &a.mediaScan
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.paths == nil {
		q.paths = make(map[string]struct{})
	}
	add := make(map[string]struct{})
	for _, path := range paths {
		if _, pending := q.paths[path]; !pending && absoluteMediaPath(path) {
			add[path] = struct{}{}
		}
	}
	if len(add)+len(q.paths) > mediaScanPathLimit {
		return false
	}
	if !q.running {
		if !a.background.Start(a.runMediaScans) {
			return false
		}
		q.running = true
	}
	q.full = q.full || full
	for path := range add {
		q.paths[path] = struct{}{}
	}
	return true
}

func (a *App) runMediaScans(parent context.Context) {
	q := &a.mediaScan
	for {
		q.mu.Lock()
		if parent.Err() != nil || !q.full && len(q.paths) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		full, pending := q.full, q.paths
		q.full, q.paths = false, nil
		q.mu.Unlock()

		paths := make([]string, 0, len(pending))
		for path := range pending {
			paths = append(paths, path)
		}
		if len(paths) != 0 {
			slices.Sort(paths)
			ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
			a.scanUpdatedMedia(ctx, paths)
			cancel()
		}
		if full {
			ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
			a.scanMediaLibraries(ctx)
			cancel()
		}
	}
}

func (a *App) scanMediaLibraries(ctx context.Context) {
	if a.db != nil {
		for source := range a.activeArrSources() {
			a.logMediaScanError(ctx, a.queueCatalogueSync(ctx, source))
		}
	}
	if runner, svc := a.localRunner(), a.localMediaService(); runner != nil && svc != nil {
		roots, err := svc.ListRoots(ctx, 0)
		a.logMediaScanError(ctx, err)
		for _, root := range roots {
			if ctx.Err() != nil {
				return
			}
			_, err := runner.ScanRoot(ctx, strconv.FormatInt(root.ID, 10))
			a.logMediaScanError(ctx, err)
		}
	}
	if a.catalog != nil && ctx.Err() == nil {
		if err := a.catalog.Sync(ctx); !errors.Is(err, catalog.ErrSyncInProgress) {
			a.logMediaScanError(ctx, err)
		}
	}
}

func (a *App) scanUpdatedMedia(ctx context.Context, paths []string) {
	if a.db == nil {
		return
	}
	localPaths := slices.Clone(paths)
	sources := a.activeArrSources()
	for source, row := range sources {
		mappings := a.arrPathMappings(ctx, row)
		for _, raw := range paths {
			if local := mappedMediaPath(mappings, raw); local != "" {
				localPaths = append(localPaths, local)
			}
		}
		// Update only the Arr item whose stored title folder was named (or
		// contains the named file). This also serves unmapped Arr libraries.
		ids, err := a.updatedArrIDs(ctx, source, row.URL, mappings, paths)
		a.logMediaScanError(ctx, err)
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			itemCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			item, err := collections.ReadArrItem(itemCtx, row, id)
			if err == nil || collections.ArrNotFound(err) {
				err = a.refreshArrItem(itemCtx, row, id, item, nil)
			}
			cancel()
			a.logMediaScanError(ctx, err)
		}
	}
	if runner, svc := a.localRunner(), a.localMediaService(); runner != nil && svc != nil {
		roots, err := svc.ListRoots(ctx, 0)
		if err != nil {
			a.logMediaScanError(ctx, err)
			return
		}
		targets, err := a.mediaScanTargets(ctx, roots, localPaths)
		a.logMediaScanError(ctx, err)
		for _, target := range targets {
			if ctx.Err() != nil {
				return
			}
			_, err := runner.Rescan(ctx, strconv.FormatInt(target.root, 10), target.rel)
			a.logMediaScanError(ctx, err)
		}
	}
}

func mappedMediaPath(mappings []ArrPathMapping, raw string) string {
	for _, m := range mappings {
		if sameArrPath(raw, m.ArrRoot) {
			return m.EtherRoot
		}
		if rel, ok := relativeArrPath(m.ArrRoot, raw); ok {
			return filepath.Join(m.EtherRoot, filepath.FromSlash(rel))
		}
	}
	return ""
}

func (a *App) updatedArrIDs(ctx context.Context, source, url string, mappings []ArrPathMapping, paths []string) ([]int, error) {
	pathExpr := store.JSONText(store.DialectOf(a.db), "data", "path")
	rows, err := a.db.QueryContext(ctx, `SELECT arr_id,COALESCE(`+pathExpr+`,'') FROM arr_titles WHERE source_id=? AND arr_url=?`, source, url)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		var folder string
		if err := rows.Scan(&id, &folder); err != nil {
			return nil, err
		}
		if !absoluteMediaPath(folder) {
			continue
		}
		local := mappedMediaPath(mappings, folder)
		for _, raw := range paths {
			if mediaFolderContains(folder, raw) || local != "" && mediaFolderContains(local, raw) {
				ids = append(ids, id)
				break
			}
		}
	}
	return ids, rows.Err()
}

func mediaFolderContains(folder, raw string) bool {
	_, child := relativeArrPath(folder, raw)
	return child || sameArrPath(folder, raw)
}

type mediaScanTarget struct {
	root int64
	rel  string
}

func (a *App) mediaScanTargets(ctx context.Context, roots []localmedia.Root, paths []string) ([]mediaScanTarget, error) {
	rootPaths := make(map[int64]string, len(roots))
	for _, root := range roots {
		rootPaths[root.ID] = canonicalFolder(root.Path)
	}
	targets := map[mediaScanTarget]struct{}{}
	missing := map[mediaScanTarget]struct{}{}
	for _, raw := range paths {
		if !filepath.IsAbs(raw) {
			continue
		}
		abs := canonicalFolder(raw)
		var candidate mediaScanTarget
		var rootLen int
		for id, root := range rootPaths {
			if rel, ok := canonicalFolderRel(root, abs); ok && len(root) > rootLen {
				candidate, rootLen = mediaScanTarget{id, rel}, len(root)
			}
		}
		if rootLen == 0 {
			continue
		}
		fi, err := os.Stat(abs)
		switch {
		case candidate.rel == "" || err == nil && fi.IsDir():
			targets[candidate] = struct{}{}
		case os.IsNotExist(err):
			missing[candidate] = struct{}{}
		case err == nil:
			targets[candidate.parent()] = struct{}{}
		}
	}
	// Distinguish deleted directories from removed files in batches. An
	// untouched sibling directory must stay outside the requested scan.
	var absent []mediaScanTarget
	for target := range missing {
		absent = append(absent, target)
	}
	for batch := range slices.Chunk(absent, 200) {
		known, err := a.knownMediaDirs(ctx, batch)
		if err != nil {
			return nil, err
		}
		for _, target := range batch {
			if !known[target] {
				target = target.parent()
			}
			targets[target] = struct{}{}
		}
	}
	result := make([]mediaScanTarget, 0, len(targets))
	for target := range targets {
		result = append(result, target)
	}
	return result, nil
}

func (t mediaScanTarget) parent() mediaScanTarget {
	t.rel = filepath.ToSlash(filepath.Dir(filepath.FromSlash(t.rel)))
	if t.rel == "." {
		t.rel = ""
	}
	return t
}

func (a *App) knownMediaDirs(ctx context.Context, targets []mediaScanTarget) (map[mediaScanTarget]bool, error) {
	args := make([]any, 0, len(targets)*2)
	for _, target := range targets {
		args = append(args, target.root, target.rel)
	}
	values := strings.TrimSuffix(strings.Repeat("(CAST(? AS BIGINT),CAST(? AS TEXT)),", len(targets)), ",")
	rows, err := a.db.QueryContext(ctx, `WITH requested(root_id,relpath) AS (VALUES `+values+`)
		SELECT d.root_id,d.relpath FROM requested r JOIN local_dirs d ON d.root_id=r.root_id AND d.relpath=r.relpath`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[mediaScanTarget]bool)
	for rows.Next() {
		var t mediaScanTarget
		if err := rows.Scan(&t.root, &t.rel); err != nil {
			return nil, err
		}
		known[t] = true
	}
	return known, rows.Err()
}

func (a *App) logMediaScanError(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil && a.log != nil {
		a.log.Warn("MediaBrowser library scan failed", "err", err)
	}
}
