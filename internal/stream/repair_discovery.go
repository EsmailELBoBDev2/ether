package stream

import (
	"context"
	"path"
	"sort"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/nzb"
	"github.com/braedonsaunders/ether/internal/par2"
)

const (
	repairMetadataBytes = 16 << 20
	maxRepairIndexes    = 8
	maxRepairVolumes    = 4
)

func (r *release) repairMetadataCandidates() []*postedFile {
	r.infoMu.RLock()
	defer r.infoMu.RUnlock()
	var indexes, volumes []*postedFile
	for _, pf := range r.files {
		if pf.file.Info.Kind != nzb.KindPar2 || !par2Readable(pf) || len(pf.file.Segments) == 0 {
			continue
		}
		if nzb.IsPar2Volume(pf.file.Name) {
			volumes = append(volumes, pf)
		} else {
			indexes = append(indexes, pf)
		}
	}
	for _, group := range [][]*postedFile{indexes, volumes} {
		sort.SliceStable(group, func(i, j int) bool {
			a, b := group[i].file, group[j].file
			if a.Info.Sample != b.Info.Sample {
				return !a.Info.Sample
			}
			return a.Bytes() < b.Bytes()
		})
	}
	return append(indexes[:min(len(indexes), maxRepairIndexes)],
		volumes[:min(len(volumes), maxRepairVolumes)]...)
}

func (e *Engine) findRepairLayout(ctx context.Context, r *release, prio core.Priority, fo fetchOpts, target *postedFile, warm bool) (*par2.Layout, map[par2.ID]*postedFile, map[*postedFile]*postedFile) {
	var candidates []*postedFile
	if warm {
		// Preserve the existing warm workload. Fallbacks are demand-driven.
		candidates = []*postedFile{r.par2IndexFile()}
	} else {
		candidates = r.repairMetadataCandidates()
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			break
		}
		var set *par2.Set
		if warm {
			set = r.loadPar2(ctx, prio, fo, candidate)
		} else {
			set = r.loadPar2Candidate(ctx, prio, fo, candidate)
		}
		if set == nil {
			continue
		}
		var layout *par2.Layout
		var files map[par2.ID]*postedFile
		var aliases map[*postedFile]*postedFile
		for id := range set.Main {
			l, err := set.RecoveryLayout(id, repairMaxSlice)
			if err != nil {
				continue
			}
			f, a := e.bindRepairFiles(ctx, r, prio, fo, set, l, warm)
			if f == nil {
				continue
			}
			if target != nil && a[target] == nil {
				covered := false
				for _, pf := range f {
					covered = covered || pf == target
				}
				if !covered {
					continue
				}
			}
			if layout != nil {
				layout = nil // this candidate has ambiguous layouts
				break
			}
			layout, files, aliases = l, f, a
		}
		if layout != nil && ctx.Err() == nil {
			b := &builder{e: e, rel: r}
			for _, block := range layout.Blocks {
				if block.Offset == 0 {
					pf := files[block.File.ID]
					if !strings.EqualFold(repairBaseName(pf), block.File.BaseName()) {
						b.nameFromPar2(pf, block.File)
					}
				}
			}
			return layout, files, aliases
		}
	}
	return nil, nil, nil
}

func (e *Engine) bindRepairFiles(ctx context.Context, r *release, prio core.Priority, fo fetchOpts, set *par2.Set, layout *par2.Layout, warm bool) (map[par2.ID]*postedFile, map[*postedFile]*postedFile) {
	files := map[par2.ID]*postedFile{}
	aliases := map[*postedFile]*postedFile{}
	used := map[*postedFile]bool{}
	probed := map[*postedFile]bool{}
	identified := map[*postedFile]*par2.File{}
	bulk := &bulkReader{e: e, r: r, prio: prio, fo: fo}
	cacheOpts := fo
	cacheOpts.allowance = newRepairAllowance(0)
	cached := &bulkReader{e: e, r: r, prio: prio, fo: cacheOpts}
	for i, b := range layout.Blocks {
		if files[b.File.ID] != nil {
			continue
		}
		var exact, folded []*postedFile
		for _, pf := range r.files {
			if r.repairParity(pf) || (pf.SizeKnown() && pf.Size() != b.File.Length) {
				continue
			}
			name := repairBaseName(pf)
			switch {
			case name == b.File.BaseName():
				exact = append(exact, pf)
			case strings.EqualFold(name, b.File.BaseName()):
				folded = append(folded, pf)
			}
		}
		matches := exact
		if len(matches) == 0 {
			matches = folded
		}
		if len(matches) == 0 {
			var candidates []*postedFile
			for _, pf := range r.files {
				if probed[pf] || used[pf] || r.repairParity(pf) || (pf.SizeKnown() && pf.Size() != b.File.Length) {
					continue
				}
				if len(probed) >= max(1, e.opts.MaxProbes) {
					break
				}
				probed[pf] = true
				candidates = append(candidates, pf)
			}
			builder := &builder{e: e, rel: r}
			ids := make([]*par2.File, len(candidates))
			if err := builder.parallel(ctx, len(candidates), func(ctx context.Context, j int) error {
				head, err := e.segmentRaw(ctx, r, candidates[j], 0, prio, fo)
				if err == nil {
					ids[j] = identifyByPar2(set, candidates[j], head)
				}
				return nil
			}); err != nil {
				return nil, nil
			}
			for j, id := range ids {
				identified[candidates[j]] = id
			}
			for _, pf := range r.files {
				if id := identified[pf]; id != nil && id.ID == b.File.ID && id.SetID == layout.ID {
					matches = append(matches, pf)
				}
			}
		}
		if len(matches) == 0 || (warm && len(matches) > 1) {
			return nil, nil
		}

		primary := matches[0]
		for _, pf := range matches {
			if used[pf] || (pf != primary && !sameRepairSlots(primary, pf)) {
				return nil, nil
			}
			if !warm {
				needsProof := len(matches) > 1
				reader := cached
				if needsProof {
					reader = bulk
				}
				verified, mismatch := repairFileEvidence(ctx, reader, pf, layout.Blocks[i:], needsProof)
				if mismatch || (needsProof && !verified) {
					return nil, nil
				}
			}
			used[pf] = true
			if pf != primary {
				aliases[pf] = primary
			}
		}
		files[b.File.ID] = primary
	}
	return files, aliases
}

func repairBaseName(pf *postedFile) string {
	return path.Base(strings.ReplaceAll(pf.Name(), `\`, "/"))
}

func sameRepairSlots(a, b *postedFile) bool {
	as, bs := a.file.Segments, b.file.Segments
	if a.numSlots() != b.numSlots() || len(as) != len(bs) {
		return false
	}
	for i, s := range as {
		if s.Number != bs[i].Number || s.Bytes <= 0 || s.Bytes != bs[i].Bytes {
			return false
		}
	}
	return true
}

// A named file can lack its first article. For a namesake group require
// content evidence for every posting before sharing its logical source slots.
func repairFileEvidence(ctx context.Context, bulk *bulkReader, pf *postedFile, blocks []par2.Block, needsProof bool) (verified, mismatch bool) {
	f := blocks[0].File
	buf := make([]byte, min(f.Length, par2.Hash16kSize))
	n, _ := bulk.readRange(ctx, pf, buf, 0)
	if pf.SizeKnown() && pf.Size() != f.Length {
		return false, true
	}
	if n == len(buf) {
		_, err := f.Verify(buf, 0)
		return err == nil, err != nil
	}
	if needsProof && f.SliceSize <= 1<<20 {
		// When the head has a hole, a later whole slice can prove identity.
		buf = make([]byte, f.SliceSize)
		for _, b := range blocks[:min(len(blocks), 4)] {
			if b.File != f {
				break
			}
			clear(buf)
			if n, _ := bulk.readRange(ctx, pf, buf[:b.Length], b.Offset); int64(n) == b.Length {
				ok := b.Verify(buf)
				return ok, !ok
			}
		}
	}
	return false, false
}
