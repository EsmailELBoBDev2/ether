package sessions

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

var directByteRange = regexp.MustCompile(`^bytes=([0-9]+-[0-9]*|-[1-9][0-9]*)$`)

// redirectOriginal runs after the scoped grant and viewer policy checks.
func (b *Broker) redirectOriginal(w http.ResponseWriter, r *http.Request, s *brokerSession) bool {
	switch s.public.Protocol {
	case "vela", "jellyfin", "emby":
	default:
		return false
	}
	if r.Method != http.MethodGet || s.format != frontend.StreamDirect || s.live || s.public.Purpose == "preview" ||
		s.decision.Kind != core.DecisionDirectPlay || s.decision.Reason == "original_runtime" {
		return false
	}
	for _, header := range []string{"Authorization", "Cookie", "X-Emby-Authorization", "X-Emby-Token", "X-MediaBrowser-Token", "X-Plex-Token",
		"If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		if len(r.Header.Values(header)) > 0 {
			return false
		}
	}
	if requestQueryCredential(r.URL) {
		return false
	}
	if ranges := r.Header.Values("Range"); len(ranges) > 0 && (len(ranges) != 1 || !directByteRange.MatchString(ranges[0])) {
		return false
	}
	deliverer, ok := b.deps.Playback.(core.MediaRedirector)
	if !ok {
		return false
	}
	link, ok := deliverer.MediaRedirect(r.Context(), s.playID, s.caps.Remote, false, r.Header.Get("Range"))
	if !ok {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, link.URL, http.StatusTemporaryRedirect)
	return true
}

// requestQueryCredential reports whether the request URL carries a viewer
// credential in its query string. Native players frequently ignore
// Referrer-Policy on redirects, so a direct 307 would expose a standing
// Jellyfin/Emby/Plex token to the third-party host in the Referer header.
func requestQueryCredential(u *url.URL) bool {
	if u == nil || u.RawQuery == "" {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return true
	}
	for key := range q {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "api_key", "apikey", "x-emby-token", "x-mediabrowser-token", "x-emby-authorization",
			"x-plex-token", "authorization", "token", "access_token", "x-ether-delivery-token":
			return true
		}
	}
	return false
}
