package artwork

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
)

// AssetFolder rejects symlink traversal, including ancestors of a chosen folder.
func AssetFolder(path string) (string, error) {
	path, _, err := assetFolderInfo(path)
	return path, err
}

func assetFolderInfo(path string) (string, os.FileInfo, error) {
	if !filepath.IsAbs(path) {
		return "", nil, fmt.Errorf("choose an absolute folder")
	}
	path = filepath.Clean(path)
	var folder os.FileInfo
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return "", nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", nil, fmt.Errorf("choose a folder without symbolic links")
		}
		if folder == nil {
			folder = info
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	return path, folder, nil
}

// LocalAssets finds owner posters in the chosen asset folder by two exact
// names: "<tmdb id>.jpg" in the folder, or "Title (Year)/poster.jpg".
//
// The owner adds files there outside Ether, so the folder's listing is kept
// with the folder's own modification time and read again only when that
// changes. Each request checks the folder once (its ancestors for symbolic
// links, and its modification time); each title is then a lookup in the
// listing. Adding or removing a file or title folder changes the folder's
// time. A poster inside a title folder does not, so for the titles that
// have a folder that one file is still checked on disk. Titles without any
// asset never touch the disk (#1566).
type LocalAssets struct {
	scan    sync.Mutex // serializes listing reads, never held by a lookup
	listing atomic.Pointer[assetListing]
}

type assetListing struct {
	root    string
	modTime time.Time
	files   map[string]struct{} // "<tmdb id>.jpg" usable regular files
	folders map[string]struct{} // real title folders, never symbolic links
}

const maxAssetBytes = 20 << 20

// Path returns the asset poster for t, or "" when the folder has none.
func (a *LocalAssets) Path(ctx context.Context, folder string, t *core.Title) string {
	if folder == "" || t == nil || (t.Type != core.TypeMovie && t.Type != core.TypeShow) {
		return ""
	}
	l, err := reqmemo.Do(ctx, "artwork:assets:"+folder, func() (*assetListing, error) {
		return a.current(folder)
	})
	if err != nil || l == nil {
		return ""
	}
	id := t.IDs.TMDB
	if id == 0 && (t.Key.Kind() == core.KindMovie || t.Key.Kind() == core.KindShow) {
		id = t.Key.TMDB()
	}
	if id > 0 {
		name := fmt.Sprintf("%d.jpg", id)
		if _, ok := l.files[name]; ok {
			return filepath.Join(l.root, name)
		}
	}
	title := fmt.Sprintf("%s (%d)", t.Title, t.Year)
	if strings.ContainsAny(title, `/\`) || title == ".." || title == "." {
		return ""
	}
	if _, ok := l.folders[title]; !ok {
		return ""
	}
	p := filepath.Join(l.root, title, "poster.jpg")
	if st, err := os.Lstat(p); err == nil && usableAsset(st) {
		return p
	}
	return ""
}

func usableAsset(st os.FileInfo) bool {
	return st.Mode().IsRegular() && st.Size() > 0 && st.Size() <= maxAssetBytes
}

// current validates the folder and returns its listing, reading the folder
// again only when its modification time differs from the kept listing's.
func (a *LocalAssets) current(folder string) (*assetListing, error) {
	root, info, err := assetFolderInfo(folder)
	if err != nil {
		return nil, err
	}
	if l := a.listing.Load(); l != nil && l.root == root && l.modTime.Equal(info.ModTime()) {
		return l, nil
	}
	a.scan.Lock()
	defer a.scan.Unlock()
	if l := a.listing.Load(); l != nil && l.root == root && l.modTime.Equal(info.ModTime()) {
		return l, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	l := &assetListing{root: root, modTime: info.ModTime(), files: map[string]struct{}{}, folders: map[string]struct{}{}}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case entry.IsDir() && entry.Type()&os.ModeSymlink == 0:
			l.folders[name] = struct{}{}
		case entry.Type().IsRegular() && strings.HasSuffix(name, ".jpg"):
			if st, err := entry.Info(); err == nil && usableAsset(st) {
				l.files[name] = struct{}{}
			}
		}
	}
	// A change while the folder was being read may carry the same time as
	// the one read before it. Keep such a listing for this request only.
	if after, err := os.Lstat(root); err == nil && after.ModTime().Equal(info.ModTime()) {
		a.listing.Store(l)
	}
	return l, nil
}
