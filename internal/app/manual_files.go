package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type manualFileBrowser struct {
	mu    sync.Mutex
	pages map[string]*manualFileScan
}

type manualFileScan struct {
	plugin, root, path string
	dir                *os.File
	fs                 *os.Root
	lastRead           time.Time
}

func (s *manualFileScan) close() {
	_ = s.dir.Close()
	_ = s.fs.Close()
}

func (b *manualFileBrowser) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for token, page := range b.pages {
		page.close()
		delete(b.pages, token)
	}
}

func (a *App) ManualFolders(ctx context.Context) ([]core.ManualFolder, error) {
	result := []core.ManualFolder{}
	if a.pluginsRT == nil || a.pluginsRT.mgr == nil {
		return result, nil
	}
	mgr := a.pluginsRT.mgr
	records, err := mgr.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if !rec.Enabled || rec.Manifest.RuntimeKind() != "hosted" || rec.Manifest.Ether.Permissions.Folders != "read" {
			continue
		}
		roots, err := mgr.HostFor(rec.ID).FoldersRoots(ctx)
		if err != nil {
			continue
		}
		for _, root := range roots {
			result = append(result, core.ManualFolder{Plugin: rec.ID, Name: rec.Name, Root: root})
		}
	}
	return result, nil
}

// ManualFiles reads one fixed-size batch from an explicitly opened folder.
// The cursor owns an open directory handle, so later pages never rescan the
// prefix. Handles are capped and expired on use or closed during shutdown.
func (a *App) ManualFiles(ctx context.Context, plugin, root, path, cursor string) (core.ManualFilePage, error) {
	if a.pluginsRT == nil || a.pluginsRT.mgr == nil {
		return core.ManualFilePage{}, core.ErrUnsupported
	}
	rec, err := a.pluginsRT.mgr.Get(ctx, plugin)
	if err != nil || !rec.Enabled || a.streamSources() == nil {
		return core.ManualFilePage{}, core.ErrNotFound
	}
	roots, err := a.pluginsRT.mgr.HostFor(plugin).FoldersRoots(ctx)
	if err != nil || !slices.Contains(roots, root) {
		return core.ManualFilePage{}, core.ErrNotFound
	}
	if path == "" {
		path = "."
	}
	if !filepath.IsLocal(path) {
		return core.ManualFilePage{}, core.ErrUnsupported
	}
	b := &a.manualFileBrowser
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for key, page := range b.pages {
		if now.Sub(page.lastRead) > 2*time.Minute {
			page.close()
			delete(b.pages, key)
		}
	}
	page := b.pages[cursor]
	if cursor != "" {
		if page == nil || page.plugin != plugin || page.root != root || page.path != path {
			return core.ManualFilePage{}, core.ErrNotFound
		}
	} else {
		if len(b.pages) >= 8 {
			var oldest string
			for key, candidate := range b.pages {
				if oldest == "" || candidate.lastRead.Before(b.pages[oldest].lastRead) {
					oldest = key
				}
			}
			b.pages[oldest].close()
			delete(b.pages, oldest)
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return core.ManualFilePage{}, err
		}
		cursor = hex.EncodeToString(random[:])
		fs, err := os.OpenRoot(root)
		if err != nil {
			return core.ManualFilePage{}, core.ErrNotFound
		}
		info, err := fs.Stat(path)
		if err != nil || !info.IsDir() {
			fs.Close()
			return core.ManualFilePage{}, core.ErrNotFound
		}
		dir, err := fs.Open(path)
		if err != nil {
			fs.Close()
			return core.ManualFilePage{}, core.ErrNotFound
		}
		if b.pages == nil {
			b.pages = map[string]*manualFileScan{}
		}
		page = &manualFileScan{plugin: plugin, root: root, path: path, dir: dir, fs: fs}
		b.pages[cursor] = page
	}
	page.lastRead = now
	entries, err := page.dir.ReadDir(32)
	if err != nil {
		page.close()
		delete(b.pages, cursor)
		if !errors.Is(err, io.EOF) {
			return core.ManualFilePage{}, core.ErrNotFound
		}
		cursor = ""
	}
	out := core.ManualFilePage{Items: []core.ManualFile{}, Next: cursor}
	checkedHeads := map[string]bool{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return core.ManualFilePage{}, err
		}
		path := filepath.Join(path, entry.Name())
		if plugin == "tv.ether.examples.local-folders" {
			top, _, _ := strings.Cut(filepath.ToSlash(path), "/")
			matched, seen := checkedHeads[top]
			if !seen {
				var key bytes.Buffer
				encoder := json.NewEncoder(&key)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode([2]string{root, top}); err != nil {
					return core.ManualFilePage{}, err
				}
				_, matched, err = a.pluginsRT.mgr.HostFor(plugin).KVGet(ctx, "matched-file-head:"+strings.TrimSuffix(key.String(), "\n"))
				if err != nil {
					return core.ManualFilePage{}, err
				}
				checkedHeads[top] = matched
			}
			if matched {
				continue
			}
		}
		item := core.ManualFile{Name: entry.Name(), Path: path, Directory: entry.IsDir()}
		if !item.Directory {
			switch strings.ToLower(filepath.Ext(path)) {
			case ".mkv", ".mp4", ".mov", ".avi", ".webm", ".ts", ".m4v", ".mpg", ".mpeg", ".wmv":
			default:
				continue
			}
			raw := filepath.Join(root, path)
			resolved, err := a.streamSources().NormalizeManualSource(ctx, core.ManualTitleSource{Plugin: plugin, Kind: "file", Ref: raw})
			if err != nil {
				continue
			}
			var n int
			err = a.db.QueryRowContext(ctx, `SELECT 1 FROM catalog_manual_sources WHERE plugin=? AND kind='file' AND ref=?`, plugin, resolved.Ref).Scan(&n)
			if err == nil {
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return core.ManualFilePage{}, err
			}
			item.Source = &resolved
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}
