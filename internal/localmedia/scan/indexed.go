package scan

import (
	"context"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// reconcileIndexedFolders checks the paths supplied by the folder manager.
// Previously indexed directories come from the database so removals can
// be reconciled even after Arr drops the last file in a directory.
func (run *scanRun) reconcileIndexedFolders(ctx context.Context, onlyDir string) error {
	if run.indexedSource != nil {
		return run.reconcileStreamedFolders(ctx, onlyDir)
	}
	dirs := slices.Sorted(maps.Keys(run.indexedDirs))
	for _, dir := range dirs {
		if onlyDir != "" && dir != onlyDir && !strings.HasPrefix(dir, onlyDir+"/") {
			continue
		}
		if err := run.waitGate(ctx); err != nil {
			return err
		}
		if err := run.reconcileIndexedDirectory(ctx, dir); err != nil || run.offline {
			return err
		}
	}
	return nil
}

type nextIndexedDirState interface {
	NextIndexedDirectory(rootID, after string) (string, bool, error)
}

func (run *scanRun) loadIndexedDir(ctx context.Context, dir string) error {
	clear(run.indexedDirs)
	files, err := run.indexedSource.Directory(ctx, dir)
	if len(files) > 0 {
		run.indexedDirs[dir] = files
	}
	return err
}

func (run *scanRun) reconcileStreamedFolders(ctx context.Context, onlyDir string) error {
	after := "" // the empty root key is handled first
	if onlyDir == "" {
		if err := run.loadIndexedDir(ctx, ""); err != nil {
			return err
		}
		if err := run.reconcileIndexedDirectory(ctx, ""); err != nil || run.offline {
			return err
		}
	} else {
		if err := run.loadIndexedDir(ctx, onlyDir); err != nil {
			return err
		}
		if err := run.reconcileIndexedDirectory(ctx, onlyDir); err != nil || run.offline {
			return err
		}
		after = onlyDir
	}
	state, _ := run.s.State.(nextIndexedDirState)
	for {
		current, exists, err := run.indexedSource.NextDirectory(ctx, after)
		if err != nil {
			return err
		}
		if state != nil {
			previous, found, err := state.NextIndexedDirectory(run.root.ID, after)
			if err != nil {
				return err
			}
			if found && (!exists || previous < current) {
				current, exists = previous, true
			}
		}
		if !exists {
			return nil
		}
		after = current
		if onlyDir != "" && !strings.HasPrefix(current, onlyDir+"/") {
			continue
		}
		if err := run.waitGate(ctx); err != nil {
			return err
		}
		if err := run.loadIndexedDir(ctx, current); err != nil {
			return err
		}
		if err := run.reconcileIndexedDirectory(ctx, current); err != nil || run.offline {
			return err
		}
	}
}

func (run *scanRun) reconcileIndexedDirectory(ctx context.Context, dir string) error {
	prior, err := run.s.State.Files(run.root.ID, dir)
	if err != nil {
		return err
	}
	byPath := make(map[string]Entry, len(prior))
	for _, entry := range prior {
		byPath[entry.RelPath] = entry
	}
	var changed, missing []Entry
	seen := make(map[string]bool)
	dirty := false
	files := run.indexedDirs[dir]
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := files[rel]
		kind := kindOf(path.Base(rel))
		if kind != Video && kind != Disc && kind != Strm {
			continue
		}
		disk := file.DiskRelPath
		if disk == "" {
			disk = rel
		}
		if !filepath.IsLocal(filepath.FromSlash(disk)) || run.ignoresFor(dir, slashClean(path.Dir(disk))).ignored(rel, false) {
			continue
		}
		if old, ok := byPath[rel]; ok && old.IndexRevision == file.IndexRevision && old.DiskRelPath == disk &&
			run.s.ReuseIndexedObservations != nil && run.s.ReuseIndexedObservations(ctx) {
			seen[rel] = true
			run.sum.FilesSeen++
			continue
		}
		entry := Entry{RootID: run.root.ID, RelPath: rel, DiskRelPath: disk, Kind: kind, Size: file.IndexedSize, Unreadable: true}
		if abs, err := run.links.Resolve(filepath.Join(run.root.Path, filepath.FromSlash(disk))); err == nil {
			if observed, err := run.entryFor(rel, disk, abs, kind); err == nil {
				entry = observed
			}
		}
		if old, ok := byPath[rel]; entry.Unreadable && ok && old.IndexKey == file.IndexKey &&
			(entry.Size == old.Size || entry.Size == 0) {
			entry.Size, entry.Key, entry.ModTime = old.Size, old.Key, old.ModTime
		}
		if err := run.noteSeen(entry, byPath, seen, &dirty, &changed); err != nil || run.offline {
			return err
		}
		run.sum.FilesSeen++
	}
	for _, entry := range prior {
		if !seen[entry.RelPath] && entry.IndexRevision != "" {
			missing = append(missing, entry)
		}
	}
	if len(missing) > 0 {
		if offline, err := run.checkOffline(); offline || err != nil {
			return err
		}
	}
	return run.reconcileDirectory(ctx, changed, missing, byPath)
}
