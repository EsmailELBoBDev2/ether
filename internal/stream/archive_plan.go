package stream

import "github.com/braedonsaunders/ether/internal/nzb"

type plannedArchive struct {
	*nzb.Set
	files []*postedFile
}

type archivePlan struct {
	sets   []*plannedArchive
	byFile map[*postedFile]*plannedArchive
}

// archivePlanLocked returns a snapshot of archive membership for the current
// file names. Callers hold infoMu while reading or building it.
func (r *release) archivePlanLocked() *archivePlan {
	if p := r.archives.Load(); p != nil {
		return p
	}
	p := buildArchivePlan(r.files, nil)
	r.archives.Store(p)
	return p
}

func buildArchivePlan(files []*postedFile, selected map[*postedFile]bool) *archivePlan {
	var volumes []*nzb.File
	byFile := make(map[*nzb.File]*postedFile)
	for _, pf := range files {
		if pf.file.Info.Kind.IsArchive() && (selected == nil || selected[pf]) {
			volumes = append(volumes, pf.file)
			byFile[pf.file] = pf
		}
	}
	p := &archivePlan{byFile: make(map[*postedFile]*plannedArchive, len(volumes))}
	for _, s := range nzb.GroupSets(volumes) {
		entry := &plannedArchive{Set: s, files: make([]*postedFile, 0, len(s.Volumes))}
		for _, f := range s.Volumes {
			pf := byFile[f]
			entry.files = append(entry.files, pf)
			p.byFile[pf] = entry
		}
		for _, f := range s.Duplicates {
			p.byFile[byFile[f]] = entry
		}
		p.sets = append(p.sets, entry)
	}
	return p
}

func (s *plannedArchive) headerChecks() []articleCheckSet {
	if s.Kind == nzb.KindRAR || s.Kind == nzb.KindSplit {
		return []articleCheckSet{{kind: s.Kind, files: s.files}}
	}
	return nil
}
