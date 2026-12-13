package app

import (
	"os"
	"path/filepath"

	"github.com/braedonsaunders/ether/internal/localmedia/scan"
)

type localArrScanFolder struct {
	path     string
	resolved bool
}

// localArrScanPaths belongs to one Arr lookup for a local root.
type localArrScanPaths struct {
	diskRoot string
	root     string
	folders  map[string]localArrScanFolder
	links    scan.LinkResolver
}

func newLocalArrScanPaths(root string, linkPaths scan.LinkPaths) *localArrScanPaths {
	root = filepath.Clean(root)
	paths := &localArrScanPaths{
		diskRoot: root,
		folders:  make(map[string]localArrScanFolder),
		links:    scan.NewLinkResolver([]string{root}, linkPaths),
	}
	paths.root = paths.folder(root).path
	return paths
}

func (p *localArrScanPaths) folder(dir string) localArrScanFolder {
	folder, ok := p.folders[dir]
	if !ok {
		folder.path, folder.resolved = resolveArrFolder(dir)
		p.folders[dir] = folder
	}
	return folder
}

func (p *localArrScanPaths) relative(path string) (string, bool) {
	path = filepath.Clean(path)
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || dir == path {
		return canonicalFolderRel(p.root, p.folder(path).path)
	}

	folder := p.folder(dir)
	leaf := filepath.Base(path)
	canonical := filepath.Join(folder.path, leaf)
	if folder.resolved {
		// Keep file links under the name the scanner indexed.
		info, err := os.Lstat(canonical)
		if err == nil {
			if scan.IsLink(info.Mode()) {
				target, err := p.links.Resolve(path)
				if err != nil {
					return "", false
				}
				st, err := os.Stat(target)
				if err != nil {
					return "", false
				}
				if st.IsDir() {
					return canonicalFolderRel(p.root, target)
				}
				if _, ok := canonicalFolderRel(p.diskRoot, path); ok {
					return canonicalFolderRel(p.diskRoot, filepath.Join(filepath.Dir(path), localArrLeafName(canonical)))
				}
				if rel, ok := canonicalFolderRel(p.root, filepath.Join(folder.path, localArrLeafName(canonical))); ok {
					return rel, true
				}
				return canonicalFolderRel(p.root, target)
			}
			canonical = filepath.Join(folder.path, localArrLeafName(canonical))
		}
	}
	// If the leaf is missing or inaccessible, the old walk falls back to
	// the canonical parent and appends the original leaf.
	return canonicalFolderRel(p.root, canonical)
}
