package app

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/localmedia/scan"
)

// localLinkPaths applies a connection's mount settings to the Local folders
// roots that cover its library folders, including existing or imported roots.
func (a *App) localLinkPaths(ctx context.Context, root string) scan.LinkPaths {
	if a.cfg == nil {
		return scan.LinkPaths{}
	}
	type connectionMount struct {
		arr, ether string
		libraries  []ArrPathMapping
	}
	var mounts []connectionMount
	var paths scan.LinkPaths
	cfg := a.cfg.Read()
	for _, row := range cfg.ArrIntegrations {
		row = cfg.ArrPathsForNode(row)
		if row.Disabled || !filepath.IsAbs(row.EtherMountPath) {
			continue
		}
		var libraries []ArrPathMapping
		for _, m := range a.arrPathMappings(ctx, row) {
			if folderCovers(root, m.EtherRoot) || folderCovers(m.EtherRoot, root) {
				libraries = append(libraries, m)
			}
		}
		if len(libraries) == 0 {
			continue
		}
		paths.Mounts = append(paths.Mounts, row.EtherMountPath)
		mounts = append(mounts, connectionMount{row.ArrMountPath, row.EtherMountPath, libraries})
	}
	if len(mounts) == 0 {
		return paths
	}
	// Prefer a more specific mount when connection mappings overlap.
	slices.SortStableFunc(mounts, func(a, b connectionMount) int {
		return len(normalizeArrPath(b.arr)) - len(normalizeArrPath(a.arr))
	})
	paths.Translate = func(link, target string) (string, bool) {
		for _, mount := range mounts {
			for _, library := range mount.libraries {
				if mapped, ok := translateMountLink(library, mount.arr, mount.ether, link, target); ok {
					return mapped, true
				}
			}
		}
		return "", false
	}
	return paths
}

func translateMountLink(library ArrPathMapping, arrMount, etherMount, link, target string) (string, bool) {
	rel, err := filepath.Rel(library.EtherRoot, link)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	raw := slashArrPath(target)
	arrTarget := raw
	if !strings.HasPrefix(raw, "/") && !arrDrivePath(raw) {
		base := normalizeArrPath(library.ArrRoot)
		arrTarget = path.Join(base, path.Dir(filepath.ToSlash(rel)), raw)
		if strings.HasPrefix(base, "//") && !strings.HasPrefix(arrTarget, "//") {
			arrTarget = "/" + arrTarget
		}
	}
	if sameArrPath(arrMount, arrTarget) {
		return etherMount, true
	}
	if suffix, ok := relativeArrPath(arrMount, arrTarget); ok {
		return filepath.Join(etherMount, filepath.FromSlash(suffix)), true
	}
	return "", false
}
