package localmedia

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// PreviewSampleCap bounds a folder preview walk.
const PreviewSampleCap = 500

var videoExts = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".mov": true, ".m4v": true,
	".webm": true, ".ts": true, ".m2ts": true, ".wmv": true, ".mpg": true,
	".mpeg": true, ".flv": true, ".ogv": true, ".3gp": true,
}

// Preview runs the identifier over a capped sample of a folder the owner is
// considering, before anything is saved (spec item 1). It reads names and
// sizes only; it never writes.
func Preview(ctx context.Context, idf Identifier, rootPath string, cap int) (PreviewCounts, error) {
	if idf == nil {
		return PreviewCounts{}, fmt.Errorf("%w: matching is not available yet", ErrInvalid)
	}
	if cap <= 0 || cap > PreviewSampleCap {
		cap = PreviewSampleCap
	}
	byDir := map[string][]Entry{}
	var counts PreviewCounts
	err := filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if d != nil && !d.IsDir() {
				counts.Unreadable++
			}
			return nil
		}
		if d.IsDir() {
			if d.Name() == "BDMV" || d.Name() == "VIDEO_TS" {
				rel, rerr := filepath.Rel(rootPath, filepath.Dir(p))
				if rerr == nil {
					relSlash := filepath.ToSlash(rel)
					dir := dirOf(relSlash)
					byDir[dir] = append(byDir[dir], Entry{RelPath: relSlash, Kind: KindDisc})
					counts.Sampled++
				}
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		var kind Kind
		switch {
		case videoExts[ext]:
			kind = KindVideo
		case ext == ".iso":
			kind = KindDisc
		case ext == ".srt" || ext == ".ass" || ext == ".ssa" || ext == ".vtt" || ext == ".sub":
			kind = KindSubtitle
		case ext == ".nfo":
			kind = KindNFO
		case ext == ".strm":
			kind = KindStrm
		default:
			return nil
		}
		if kind != KindVideo && kind != KindDisc {
			return nil // sidecars ride along with their video in the real scan
		}
		if counts.Sampled >= cap {
			counts.Capped = true
			return filepath.SkipAll
		}
		rel, rerr := filepath.Rel(rootPath, p)
		if rerr != nil {
			return nil
		}
		relSlash, rerr := NormalizeRelPath(filepath.ToSlash(rel))
		if rerr != nil {
			return nil
		}
		info, ierr := d.Info()
		e := Entry{RelPath: relSlash, Kind: kind}
		if ierr == nil {
			e.Size, e.ModTime = info.Size(), info.ModTime()
		} else {
			e.Unreadable = true
			counts.Unreadable++
		}
		dir := dirOf(relSlash)
		byDir[dir] = append(byDir[dir], e)
		counts.Sampled++
		return nil
	})
	if err != nil {
		return PreviewCounts{}, err
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	shows := map[string]bool{}
	for _, dir := range dirs {
		props, perr := idf.Propose(ctx, rootPath, dir, byDir[dir])
		if perr != nil {
			return PreviewCounts{}, perr
		}
		for _, p := range props {
			arr := p.Source == "arr"
			switch {
			case p.Kind == "personal" && !arr:
				counts.Personal++
			case len(p.Candidates) == 0 || p.NeedsLook || (!arr && p.Confidence < MatchThreshold):
				counts.NeedsLook++
			case p.Kind == "movie":
				counts.Movies++
			case p.Kind == "episode":
				c := p.Candidates[0]
				shows[fmt.Sprintf("%d|%s|%d|%d", c.TMDB, c.IMDB, c.TVDB, c.AniDB)] = true
			}
		}
	}
	counts.Shows = len(shows)
	return counts, nil
}
