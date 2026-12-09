package caps

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

var directByteRange = regexp.MustCompile(`^bytes=([0-9]+-[0-9]*|-[1-9][0-9]*)$`)

// DirectRequestRelayReason checks request-level preconditions shared across
// frontends (Plex, Jellyfin, Emby, Vela) before handing an original-file read
// off to an external provider URL.
//
// When allowed is false, Ether must relay the request; a non-empty reason is
// suitable for NoteMediaRelay.
func DirectRequestRelayReason(r *http.Request, client core.ClientCaps, checkSameOrigin bool) (allowed bool, reason string) {
	if RequestHeaderCredential(r) {
		return false, "this request uses account headers"
	}
	return DirectRequestCompatibility(r, client, checkSameOrigin)
}

// DirectRequestCompatibility checks range and same-origin requirements after
// the caller has established that the request's credentials are safe.
func DirectRequestCompatibility(r *http.Request, client core.ClientCaps, checkSameOrigin bool) (allowed bool, reason string) {
	if !DirectRangeRequest(r) {
		return false, ""
	}
	if checkSameOrigin && NeedsSameOriginMedia(client, r.Header.Get("Sec-Fetch-Mode")) {
		return false, "this app requires media from Ether"
	}
	return true, ""
}

// RequestHeaderCredential reports whether r carries a standing viewer
// credential in a request header. Only the client knows which headers survive
// cross-origin redirects, so reads with header credentials keep relaying.
func RequestHeaderCredential(r *http.Request) bool {
	return RequestHeaderCredentialOtherThan(r, "")
}

// RequestHeaderCredentialOtherThan checks for credential fields beyond a
// specific header whose treatment the caller has already verified.
func RequestHeaderCredentialOtherThan(r *http.Request, except string) bool {
	if r == nil {
		return false
	}
	for _, header := range []string{"Authorization", "Cookie", "X-Emby-Authorization", "X-Emby-Token", "X-MediaBrowser-Token", "X-Plex-Token"} {
		if header != except && len(r.Header.Values(header)) > 0 {
			return true
		}
	}
	return false
}

// RequestQueryCredential reports whether u carries a viewer credential in its
// query string. Native players frequently ignore Referrer-Policy on redirects,
// so a direct 307 from a URL carrying a token would expose it in Referer.
func RequestQueryCredential(u *url.URL) bool {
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

// DirectRangeRequest reports whether r uses unconditional range semantics with
// either no Range header or a single standard byte range that a CDN edge
// answers identically to Ether. Conditional validators and multi-range or
// nonstandard Range headers stay on Ether's range handler.
func DirectRangeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, field := range []string{"If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		if len(r.Header.Values(field)) > 0 {
			return false
		}
	}
	ranges := r.Header.Values("Range")
	return len(ranges) == 0 || (len(ranges) == 1 && directByteRange.MatchString(ranges[0]))
}

// NeedsSameOriginMedia reports whether a browser playback client may issue CORS
// media reads or otherwise rely on same-origin media responses. Redirects
// cannot supply the CDN's CORS headers, including those needed to read Range
// responses. Native players such as Findroid, Swiftfin, Infuse, SenPlayer, and
// VidHub use the normal file path.
func NeedsSameOriginMedia(client core.ClientCaps, fetchMode string) bool {
	if strings.EqualFold(strings.TrimSpace(fetchMode), "cors") {
		return true
	}
	product := strings.ToLower(strings.TrimSpace(client.Product))
	if product == "jellyfin web" || product == "jellyfin-web" ||
		strings.Contains(product, "emby web") || strings.Contains(product, "plex web") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(client.Platform), "web")
}
