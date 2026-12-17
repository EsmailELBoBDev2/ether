package localmedia

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/braedonsaunders/ether/internal/localmedia/scan"
)

var ErrUnsafeLinkMount = errors.New("Choose a folder that leaves out Ether’s data folder and the drive’s top level.")

func containsPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

// resolveExistingParents also handles a folder on a drive that is currently
// offline. Existing aliases in the path still need to be checked.
func resolveExistingParents(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolveExistingParents(parent), filepath.Base(path))
}

func (s *Service) linkMountAllowed(path string) bool {
	path = filepath.Clean(path)
	real := resolveExistingParents(path)
	if filepath.Dir(path) == path || filepath.Dir(real) == real {
		return false
	}
	if s.dataDir == "" {
		return true
	}
	dataDir, err := filepath.Abs(s.dataDir)
	if err != nil {
		return false
	}
	realData := resolveExistingParents(dataDir)
	return !containsPath(path, dataDir) && !containsPath(real, realData) && !containsPath(realData, real)
}

// groupLinkTarget groups paths by mount. When the enclosing mount is the
// filesystem root, use the first directory (two under common mount parents)
// as the grouping boundary instead of suggesting the whole filesystem.
func groupLinkTarget(dir string, mounts []string) (group, candidate string) {
	for _, mount := range mounts {
		if containsPath(mount, dir) {
			return mount, mount
		}
	}
	for top := dir; filepath.Dir(top) != top; top = filepath.Dir(top) {
		parent := filepath.Dir(top)
		switch strings.ToLower(filepath.Base(parent)) {
		case "mnt", "media", "volumes":
			if filepath.Dir(filepath.Dir(parent)) == filepath.Dir(parent) {
				return top, top
			}
		}
		if filepath.Dir(parent) == parent {
			return top, dir
		}
	}
	return "", ""
}

func (s *Service) summarizeSkippedLinks(sum scan.Summary) SkippedLinks {
	summary := SkippedLinks{Count: len(sum.SkippedLinks), BrokenCount: sum.BrokenLinkCount}
	if len(sum.RejectedLinkTargets) == 0 {
		return summary
	}
	mounts := linkMountPoints()
	type targetGroup struct {
		path  string
		count int
	}
	groups := make(map[string]targetGroup)
	for _, resolved := range sum.RejectedLinkTargets {
		dir := resolved
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			dir = filepath.Dir(resolved)
		}
		key, dir := groupLinkTarget(dir, mounts)
		if key == "" {
			continue
		}
		group := groups[key]
		if group.count == 0 {
			group.path = dir
		} else {
			for !containsPath(group.path, dir) {
				group.path = filepath.Dir(group.path)
			}
		}
		group.count++
		groups[key] = group
	}
	best := 0
	for _, group := range groups {
		if (group.count > best || group.count == best && group.path < summary.Target) && s.linkMountAllowed(group.path) {
			summary.Target = group.path
			summary.TargetCount = group.count
			best = group.count
		}
	}
	return summary
}

func (s *Service) saveSkippedLinks(ctx context.Context, root Root, sum scan.Summary) error {
	summary := s.summarizeSkippedLinks(sum)
	if summary == root.SkippedLinks {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.fenceScan(ctx, tx, root.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE local_roots SET skipped_link_count=?, skipped_link_target=?, skipped_link_target_count=?, broken_link_count=?
		WHERE id=? AND link_mount=?`, summary.Count, summary.Target, summary.TargetCount, summary.BrokenCount, root.ID, root.LinkMount); err != nil {
		return err
	}
	return tx.Commit()
}
