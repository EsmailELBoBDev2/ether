package livetv

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

const (
	dvrFileExtension      = ".ts"
	dvrFileIDLength       = 12
	dvrFileComponentLimit = 255
	// The final name adds " (", the ID, ")" and the extension. The working
	// file appends .partial as well.
	dvrFileStemLimit = dvrFileComponentLimit - (3 + dvrFileIDLength + len(dvrFileExtension) + len(dvrPartialSuffix))
)

// dvrRelPath names a recording inside the recordings folder, in the
// layout media servers and people both read:
//
//	TV/<Show>/Season 01/<Show> - S01E02 - <Episode> (2026-11-27 2100).ts
//	TV/<Show>/<Show> - 2026-11-27 2100 - <Episode>.ts
//	Movies/<Title> (<Year>)/<Title> (<Year>).ts
func dvrRelPath(p dvr.Programme) string {
	stamp := p.Start.Local().Format("2006-01-02 1504")
	if p.IsMovie() {
		title := dvrSafeName(p.Title, "Movie")
		if y := p.Year(); y > 0 {
			title = fmt.Sprintf("%s (%d)", title, y)
		}
		return filepath.Join("Movies", title, title+dvrFileExtension)
	}
	show := dvrSafeName(p.Show(), "Recording")
	episode := dvrSafeName(p.EpisodeTitle, "")
	if p.Episode > 0 {
		name := fmt.Sprintf("%s - S%02dE%02d", show, p.Season, p.Episode)
		suffix := " (" + stamp + ")"
		name = dvrAppendEpisodeName(name, episode, dvrFileStemLimit-len(suffix))
		return filepath.Join("TV", show, fmt.Sprintf("Season %02d", p.Season), name+suffix+dvrFileExtension)
	}
	name := show + " - " + stamp
	if !strings.EqualFold(episode, show) {
		name = dvrAppendEpisodeName(name, episode, dvrFileStemLimit)
	}
	return filepath.Join("TV", show, name+dvrFileExtension)
}

func dvrAppendEpisodeName(stem, episode string, limit int) string {
	const separator = " - "
	episode = dvrTruncateName(episode, limit-len(stem)-len(separator))
	if episode == "" {
		return stem
	}
	return stem + separator + episode
}

func dvrTruncateName(name string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(name) > limit {
		for !utf8.RuneStart(name[limit]) {
			limit--
		}
		name = strings.TrimRight(name[:limit], ". ")
	}
	return name
}

// dvrSafeName keeps a title usable as one path element on Linux, macOS,
// Windows shares and NAS file systems.
func dvrSafeName(s, fallback string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r):
			space = true
		case unicode.IsSpace(r):
			space = true
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	out := dvrTruncateName(strings.Trim(b.String(), ". "), 120)
	if out == "" {
		return fallback
	}
	return out
}

// dvrInside reports whether path is inside dir, so a stored path can never
// make the recorder or the cleaner touch other files.
func dvrInside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." && !filepath.IsAbs(rel)
}

// dvrSafeParent checks the actual parent directory as well as the stored path.
func dvrSafeParent(dir, path string) bool {
	if !dvrInside(dir, path) {
		return false
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	return err == nil && (parent == root || dvrInside(root, parent))
}
