package scan

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// listAndDiff reads one directory, diffs it, records its fingerprint, and
// returns its subdirectories.
func (run *scanRun) listAndDiff(ctx context.Context, rel, diskRel, abs string, dirInfo os.FileInfo, priorFP DirFingerprint, haveFP bool, knownSubs []string, childAncestors []FileKey) ([]subDir, error) {
	s := run.s
	run.pendingInDir = 0
	release := s.acquire(run.device, run.class)
	f, err := os.Open(abs)
	if err != nil {
		release()
		return nil, nil // unreadable: skip, lose nothing
	}
	var raw []os.DirEntry
	for {
		chunk, rerr := f.ReadDir(1000)
		raw = append(raw, chunk...)
		if errors.Is(rerr, io.EOF) || rerr != nil {
			break
		}
	}
	_ = f.Close()
	release()
	sort.Slice(raw, func(i, j int) bool { return raw[i].Name() < raw[j].Name() })

	// A full walk that finds differences under an unmoved fingerprint
	// proves directory times unreliable on this root.
	fingerprintMoved := !haveFP || !priorFP.ModTime.Equal(dirInfo.ModTime()) || priorFP.EntryCount != len(raw)

	ign := loadIgnores(abs, rel)

	prior, err := s.State.Files(run.root.ID, rel)
	if err != nil {
		return nil, err
	}
	priorByKey := make(map[string]Entry, len(prior))
	for _, p := range prior {
		priorByKey[fold(p.RelPath)] = p
	}
	seen := make(map[string]bool, len(prior))
	presentSubs := make(map[string]bool)
	var subs []subDir
	var addedHere []Entry
	dirChanged := false

	currentFiles := 0
	for _, de := range raw {
		name := de.Name()
		if isClutter(name) || isPartialName(name) {
			continue
		}
		childRel := joinRel(rel, normName(name))
		childDiskRel := joinRel(diskRel, name)
		childAbs := filepath.Join(abs, name)
		isDir := de.IsDir()
		var linkTarget string
		if de.Type()&fs.ModeSymlink != 0 {
			resolved, ok := run.resolveLink(childAbs)
			if !ok {
				run.sum.SkippedLinks = append(run.sum.SkippedLinks, childRel)
				continue
			}
			linkTarget = resolved
			if st, serr := os.Stat(resolved); serr == nil && st.IsDir() {
				isDir = true
			}
		}
		if ign.ignored(childRel, isDir) {
			continue
		}
		if isDir {
			statAbs := childAbs
			if linkTarget != "" {
				statAbs = linkTarget
			}
			if isDiscDir(statAbs) {
				e, ok := run.entryFor(childRel, childDiskRel, statAbs, Disc)
				if ok {
					run.noteSeen(e, priorByKey, seen, &dirChanged, &addedHere, ctx)
					if run.emitErr != nil {
						return nil, run.emitErr
					}
					currentFiles++
				}
				continue
			}
			// Loop detection: a directory whose key is already an ancestor.
			if st, serr := os.Stat(statAbs); serr == nil {
				k := fileKeyOf(statAbs, st)
				if !k.IsZero() && keyIn(k, childAncestors) {
					run.sum.SkippedLinks = append(run.sum.SkippedLinks, childRel)
					continue
				}
			}
			presentSubs[fold(childRel)] = true
			subs = append(subs, subDir{rel: childRel, diskRel: childDiskRel, abs: statAbs, ancestors: childAncestors})
			continue
		}
		kind := kindOf(name)
		if kind == Other {
			continue
		}
		e, ok := run.entryFor(childRel, childDiskRel, childAbs, kind)
		if !ok {
			continue
		}
		currentFiles++
		run.noteSeen(e, priorByKey, seen, &dirChanged, &addedHere, ctx)
		if run.emitErr != nil {
			return nil, run.emitErr
		}
	}

	// Missing: recorded here, not seen. Pair with adds from this directory
	// first (the common rename), then the bounded cross-directory window.
	var missingHere []Entry
	for _, p := range prior {
		if !seen[fold(p.RelPath)] {
			missingHere = append(missingHere, p)
		}
	}
	if len(missingHere) > 0 {
		dirChanged = true
	}
	addedHere, missingHere = pairMoves(addedHere, missingHere, func(c Change) {
		if run.emitErr == nil {
			run.emitErr = run.emit(ctx, c)
		}
	})
	if run.emitErr != nil {
		return nil, run.emitErr
	}
	for _, e := range addedHere {
		for _, c := range run.moves.addAdded(e) {
			if err := run.emit(ctx, c); err != nil {
				return nil, err
			}
		}
	}
	for _, e := range missingHere {
		if err := run.movesMissing(ctx, e); err != nil {
			return nil, err
		}
	}
	// Vanished subdirectories: their recorded files go Missing.
	for _, ks := range knownSubs {
		if !presentSubs[fold(ks)] {
			dirChanged = true
			if err := run.emitMissingTree(ctx, ks); err != nil {
				return nil, err
			}
		}
	}
	if dirChanged && haveFP && !fingerprintMoved {
		run.sum.Status.DirTimesUnreliable = true
		run.force = true
	}
	run.sum.FilesSeen += int64(currentFiles)
	// While anything here is still settling, keep the old fingerprint so
	// the next scan lists this directory again and re-checks it.
	if run.pendingInDir == 0 {
		fp := DirFingerprint{ModTime: dirInfo.ModTime(), EntryCount: len(raw)}
		if err := s.Sink.DirSeen(run.root.ID, rel, fp); err != nil {
			return nil, err
		}
	}
	return subs, nil
}

// noteSeen compares a current entry with its prior record.
func (run *scanRun) noteSeen(e Entry, priorByKey map[string]Entry, seen map[string]bool, dirChanged *bool, addedHere *[]Entry, ctx context.Context) {
	seen[fold(e.RelPath)] = true
	p, ok := priorByKey[fold(e.RelPath)]
	if !ok {
		*dirChanged = true
		if run.settled(e) {
			*addedHere = append(*addedHere, e)
		} else {
			run.pendingInDir++
			run.sum.Pending = append(run.sum.Pending, e)
		}
		return
	}
	if p.Size != e.Size || !p.ModTime.Equal(e.ModTime) {
		*dirChanged = true
		if run.settled(e) {
			if run.emitErr == nil {
				run.emitErr = run.emit(ctx, Change{Op: Modified, Entry: e})
			}
		} else {
			run.pendingInDir++
			run.sum.Pending = append(run.sum.Pending, e)
		}
	}
}

// settled reports whether a file stopped changing long enough ago. A disc
// folder's mtime is its folder mtime; the same rule applies.
func (run *scanRun) settled(e Entry) bool {
	return !e.ModTime.After(run.now.Add(-run.s.settleAge()))
}

func (run *scanRun) entryFor(rel, diskRel, abs string, kind Kind) (Entry, bool) {
	release := run.s.acquire(run.device, run.class)
	st, err := os.Stat(abs)
	release()
	if err != nil {
		return Entry{}, false
	}
	size := st.Size()
	if st.IsDir() {
		size = 0
	}
	return Entry{
		RootID: run.root.ID, RelPath: rel, DiskRelPath: diskRel,
		Size: size, ModTime: st.ModTime(), Kind: kind,
		Key: fileKeyOf(abs, st),
	}, true
}

// resolveLink follows a symlink only when the target stays inside one of
// the registered roots.
func (run *scanRun) resolveLink(abs string) (string, bool) {
	target, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	target = filepath.Clean(target)
	for _, r := range run.s.roots {
		rootAbs, err := filepath.EvalSymlinks(r.Path)
		if err != nil {
			rootAbs = r.Path
		}
		if pathInside(filepath.Clean(rootAbs), target) {
			return target, true
		}
	}
	return "", false
}

func pathInside(root, target string) bool {
	if fold(root) == fold(target) {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func keyIn(k FileKey, list []FileKey) bool {
	for _, x := range list {
		if x == k {
			return true
		}
	}
	return false
}

func isDiscDir(abs string) bool {
	for _, name := range []string{"BDMV", "VIDEO_TS"} {
		if st, err := os.Stat(filepath.Join(abs, name)); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

var _ = time.Second
