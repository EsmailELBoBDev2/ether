package app

import (
	"net/http"

	"github.com/braedonsaunders/ether/internal/perfharness"
)

// These are commands carried by GET in the Plex wire protocol. Keep
// measuring their work and require it to stay flat at both scales.
func routeSweepAllowList() perfharness.SweepAllowList {
	list := perfharness.SweepAllowList{}
	for path, reason := range map[string]string{
		"/:/progress":   "legacy Plex clients report playback position with GET",
		"/:/rate":       "legacy Plex clients save a rating with GET",
		"/:/scrobble":   "legacy Plex clients mark titles watched with GET",
		"/:/unscrobble": "legacy Plex clients mark titles unwatched with GET",
	} {
		list[perfharness.MatrixRouteKey{Surface: "plex", Method: http.MethodGet, Pattern: path}] = map[string]string{"write": reason}
	}
	return list
}
