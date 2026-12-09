package app

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/braedonsaunders/ether/internal/collections"
)

// Arr path translation helpers. Since 0.4 these serve only folder
// discovery and Arr identity lookup (localArrForRoot); Arr files
// themselves are scanned and played as native local files.

func slashArrPath(raw string) string { return strings.ReplaceAll(raw, "\\", "/") }

func relativeArrPath(root, raw string) (string, bool) {
	if root == "" {
		return "", false
	}
	root = strings.TrimRight(slashArrPath(root), "/")
	var relative string
	if arrDrivePath(root) || strings.HasPrefix(root, "//") || filepath.Separator == '\\' {
		segments := strings.Count(root, "/") + 2
		parts := strings.SplitN(raw, "/", segments)
		if len(parts) != segments || !strings.EqualFold(strings.Join(parts[:segments-1], "/"), root) {
			return "", false
		}
		relative = parts[segments-1]
	} else {
		var ok bool
		relative, ok = strings.CutPrefix(raw, root+"/")
		if !ok {
			return "", false
		}
	}
	return relative, filepath.IsLocal(filepath.FromSlash(relative)) && path.Clean(relative) == relative
}

func arrDrivePath(raw string) bool {
	return len(raw) > 1 && raw[1] == ':'
}

// arrPlaybackPath names the Arr file for a movie (season and episode
// zero) or one episode, in Arr path terms.
func arrPlaybackPath(item collections.ArrItem, season, episode int) string {
	if episode == 0 && item.HasFile {
		return collections.ArrFilePath(item.Path, item.MovieFile)
	}
	for _, file := range item.EpisodePaths {
		if file.Season == season && file.Episode == episode {
			return file.Path
		}
	}
	return ""
}
