package transcode

import (
	"net/http"
	urlpath "path"
	"strings"
)

// A public session ID survives seek and track restarts, but its bytes do not.
// Scope every advertised HLS media resource to the concrete session instance.
// The prefix lives in the filename so relative URLs and frontend route shapes
// (including Plex's base/rung directories) keep working.
func (s *Session) scopeMediaName(name string) string {
	if s.isDASH() || s.mediaGeneration == "" {
		return name
	}
	dir, file := urlpath.Split(name)
	return dir + "g-" + s.mediaGeneration + "-" + file
}

func splitMediaGeneration(name string) (generation, file string, ok bool) {
	if len(name) < 36 || !strings.HasPrefix(name, "g-") || name[34] != '-' {
		return "", "", false
	}
	generation = name[2:34]
	for _, c := range generation {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", "", false
		}
	}
	file = name[35:]
	return generation, file, file != ""
}

// HLSMediaGenerationFromName returns the generation of a scoped media name.
func HLSMediaGenerationFromName(name string) string {
	generation, _, _ := splitMediaGeneration(name)
	return generation
}

// HLSRenditionPlaylistName binds a variant URL to this presentation.
func (s *Session) HLSRenditionPlaylistName() string {
	return s.scopeMediaName("index.m3u8")
}

// IsScopedRenditionPlaylistName reports whether name addresses a generated variant playlist.
func IsScopedRenditionPlaylistName(name string) bool {
	_, file, ok := splitMediaGeneration(name)
	return ok && file == "index.m3u8"
}

// IsScopedSegmentName reports whether name addresses a generated HLS resource.
func IsScopedSegmentName(name string) bool {
	if _, _, scoped := splitMediaGeneration(name); !scoped {
		return false
	}
	_, ok := ParseSegmentName(name)
	return ok
}

// CheckHLSMediaGeneration lets the broker reject an obsolete segment before
// looking up a rendition that may have disappeared in the replacement.
func (s *Session) CheckHLSMediaGeneration(w http.ResponseWriter, r *http.Request, playlist string) bool {
	return s.checkMediaGeneration(w, r, playlist)
}

func (s *Session) acceptMediaGeneration(w http.ResponseWriter, r *http.Request) bool {
	return s.checkMediaGeneration(w, r, "")
}

func (s *Session) checkMediaGeneration(w http.ResponseWriter, r *http.Request, playlist string) bool {
	if s.isDASH() || s.mediaGeneration == "" {
		return true
	}
	generation, _, ok := splitMediaGeneration(urlpath.Base(r.URL.Path))
	if !ok || generation != s.mediaGeneration {
		// Never let a delayed range request for old bytes reach a new producer.
		if playlist != "" {
			w.Header().Add("Link", "<"+playlist+">; rel=alternate; type=application/vnd.apple.mpegurl")
		}
		w.Header().Set("Cache-Control", "no-store")
		if ok && s.fixedVelaQuality() {
			w.Header().Set("Retry-After", "1")
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return false
		}
		w.Header().Set("X-Ether-Playback-Error", "media_generation_expired")
		http.Error(w, "media generation expired", http.StatusGone)
		return false
	}
	return true
}

// HLSMediaGeneration identifies the presentation already given to the client.
func (s *Session) HLSMediaGeneration() string { return s.mediaGeneration }
