package scan

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// LinkPaths describes the additional folders a root's links may reach.
// Translate is called with the path of a link and its raw target when
// the target cannot be reached through the native filesystem.
type LinkPaths struct {
	Mounts    []string
	Translate func(link, target string) (string, bool)
}

type linkRoot struct {
	path string
	real string
}

// LinkResolver holds the allowed folders for one filesystem operation.
type LinkResolver struct {
	roots     []linkRoot
	translate func(link, target string) (string, bool)
}

func NewLinkResolver(roots []string, paths LinkPaths) LinkResolver {
	r := LinkResolver{translate: paths.Translate}
	seen := make(map[string]bool)
	for _, name := range append(append([]string(nil), roots...), paths.Mounts...) {
		name, err := filepath.Abs(name)
		if err != nil || seen[name] {
			continue
		}
		seen[name] = true
		if real, err := filepath.EvalSymlinks(name); err == nil {
			r.roots = append(r.roots, linkRoot{path: name, real: real})
		}
	}
	return r
}

// ErrLinkOutside marks a link that leads outside all allowed folders.
var ErrLinkOutside = errors.New("link target is outside the allowed folders")

func (r LinkResolver) Resolve(name string) (string, error) {
	name, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	for depth := 0; depth < 40; depth++ {
		real, err := filepath.EvalSymlinks(name)
		if err == nil {
			if _, _, ok := r.locate(real, true); ok {
				return real, nil
			}
			err = ErrLinkOutside
		}
		if r.translate == nil {
			return "", err
		}
		mapped, ok := r.translatePath(name)
		if !ok {
			return "", err
		}
		name = mapped
	}
	return "", ErrLinkOutside
}

func (r LinkResolver) locate(name string, canonical bool) (linkRoot, string, bool) {
	var best linkRoot
	var bestRel string
	for _, root := range r.roots {
		base := root.path
		if canonical {
			base = root.real
		}
		rel, err := filepath.Rel(base, name)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		bestBase := best.path
		if canonical {
			bestBase = best.real
		}
		if len(base) > len(bestBase) {
			best, bestRel = root, rel
		}
	}
	return best, bestRel, best.path != ""
}

// translatePath finds a link component through os.Root before interpreting
// its target. The remaining components are relative to the translated link.
func (r LinkResolver) translatePath(name string) (string, bool) {
	base, rel, ok := r.locate(name, false)
	if !ok || rel == "." {
		return "", false
	}
	root, err := os.OpenRoot(base.path)
	if err != nil {
		return "", false
	}
	defer root.Close()
	parts := strings.Split(rel, string(filepath.Separator))
	for i := range parts {
		prefix := filepath.Join(parts[:i+1]...)
		info, err := root.Lstat(prefix)
		if err != nil {
			break
		}
		if !IsLink(info.Mode()) {
			continue
		}
		if target, err := root.Readlink(prefix); err == nil {
			if mapped, ok := r.translate(filepath.Join(base.path, prefix), target); ok {
				return filepath.Join(mapped, filepath.Join(parts[i+1:]...)), true
			}
		}
	}
	return "", false
}

// IsLink includes directory junctions reported as reparse points on Windows.
func IsLink(mode fs.FileMode) bool {
	return mode&fs.ModeSymlink != 0 || filepath.Separator == '\\' && mode&fs.ModeIrregular != 0
}

// Open resolves a link then opens it relative to an allowed root so a
// concurrent link change cannot redirect the open outside that folder.
func (r LinkResolver) Open(name string) (*os.File, error) {
	real, err := r.Resolve(name)
	if err != nil {
		return nil, err
	}
	base, rel, ok := r.locate(real, true)
	if !ok {
		return nil, ErrLinkOutside
	}
	root, err := os.OpenRoot(base.real)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}
