package scan

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ignoreSet holds .plexignore/.etherignore patterns for one directory.
// Patterns are gitignore-style: `*` within a name, `**` across folders, a
// trailing `/` for folders only, a leading `/` anchored at the directory
// holding the ignore file, `!` to un-ignore, `#` comments.
type ignoreSet struct {
	base  string // rel dir holding the ignore files
	rules []ignoreRule
}

type ignoreRule struct {
	pattern string
	negate  bool
	dirOnly bool
	rooted  bool
}

func loadIgnores(absDir, relDir string) *ignoreSet {
	set := &ignoreSet{base: relDir}
	for _, name := range []string{".etherignore", ".plexignore"} {
		data, err := os.ReadFile(filepath.Join(absDir, name))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			r := ignoreRule{pattern: line}
			if strings.HasPrefix(r.pattern, "!") {
				r.negate = true
				r.pattern = r.pattern[1:]
			}
			if strings.HasSuffix(r.pattern, "/") {
				r.dirOnly = true
				r.pattern = strings.TrimSuffix(r.pattern, "/")
			}
			if strings.HasPrefix(r.pattern, "/") {
				r.rooted = true
				r.pattern = strings.TrimPrefix(r.pattern, "/")
			}
			set.rules = append(set.rules, r)
		}
	}
	return set
}

func (set *ignoreSet) ignored(rel string, isDir bool) bool {
	if set == nil || len(set.rules) == 0 {
		return false
	}
	// Patterns apply to the path relative to the ignore file's directory.
	relToBase := rel
	if set.base != "" {
		relToBase = strings.TrimPrefix(rel, set.base+"/")
	}
	ignored := false
	for _, r := range set.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if matchPattern(r.pattern, relToBase, r.rooted) {
			ignored = !r.negate
		}
	}
	return ignored
}

func matchPattern(pattern, rel string, rooted bool) bool {
	if strings.Contains(pattern, "**") {
		return matchDoubleStar(pattern, rel)
	}
	if rooted || strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, rel)
		return ok
	}
	// No slash: match any path element.
	for _, part := range strings.Split(rel, "/") {
		if ok, _ := path.Match(pattern, part); ok {
			return true
		}
	}
	return false
}

func matchDoubleStar(pattern, rel string) bool {
	parts := strings.Split(pattern, "**")
	if len(parts) == 2 {
		pre := strings.TrimSuffix(parts[0], "/")
		suf := strings.TrimPrefix(parts[1], "/")
		if pre != "" && !strings.HasPrefix(rel, pre) {
			return false
		}
		if suf == "" {
			return true
		}
		// Suffix may match the tail at any depth.
		segs := strings.Split(rel, "/")
		for i := range segs {
			if ok, _ := path.Match(suf, strings.Join(segs[i:], "/")); ok {
				return true
			}
			if ok, _ := path.Match(suf, segs[i]); ok && !strings.Contains(suf, "/") {
				return true
			}
		}
		return false
	}
	ok, _ := path.Match(pattern, rel)
	return ok
}
