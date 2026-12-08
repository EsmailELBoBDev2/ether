package sessions

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/caps"
)

var directByteRange = regexp.MustCompile(`^bytes=([0-9]+-[0-9]*|-[1-9][0-9]*)$`)

const (
	// directDeliveryHopTTL bounds how long an unanswered credential-free first
	// hop stays valid. A player follows the 307 immediately; the minute only
	// covers a slow client start.
	directDeliveryHopTTL = time.Minute
	// directDeliveryHopMax bounds the store against abandoned first hops.
	directDeliveryHopMax = 256
)

type directDeliveryHop struct {
	sessionID string
	protocol  frontend.Protocol
	viewerID  int64
	playID    string
	expires   time.Time
	seq       uint64
}

// directDeliveryHopStore mints single-use, session-bound tokens for the
// credential-free first hop of /sessions/media/{id}/{grant}/file redirects.
// Consuming the hop token before answering with the external source URL ensures
// a player that ignores Referrer-Policy never exposes the live session grant
// (only an already-spent hop token).
type directDeliveryHopStore struct {
	mu      sync.Mutex
	byToken map[string]directDeliveryHop
	seq     uint64
}

func (s *directDeliveryHopStore) mint(now time.Time, sessionID string, protocol frontend.Protocol, viewerID int64, playID string) string {
	if s == nil || sessionID == "" || viewerID == 0 || playID == "" {
		return ""
	}
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byToken == nil {
		s.byToken = map[string]directDeliveryHop{}
	}
	for key, hop := range s.byToken {
		if !hop.expires.After(now) {
			delete(s.byToken, key)
		}
	}
	for len(s.byToken) >= directDeliveryHopMax {
		oldest, oldestSeq := "", uint64(0)
		for key, hop := range s.byToken {
			if oldest == "" || hop.seq < oldestSeq {
				oldest, oldestSeq = key, hop.seq
			}
		}
		delete(s.byToken, oldest)
	}
	s.seq++
	s.byToken[token] = directDeliveryHop{
		sessionID: sessionID,
		protocol:  protocol,
		viewerID:  viewerID,
		playID:    playID,
		expires:   now.Add(directDeliveryHopTTL),
		seq:       s.seq,
	}
	return token
}

func (s *directDeliveryHopStore) take(now time.Time, token, sessionID string, protocol frontend.Protocol) (directDeliveryHop, bool) {
	if s == nil || token == "" || sessionID == "" {
		return directDeliveryHop{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hop, ok := s.byToken[token]
	if !ok {
		return directDeliveryHop{}, false
	}
	delete(s.byToken, token)
	if hop.sessionID != sessionID || (protocol != "" && hop.protocol != protocol) || !hop.expires.After(now) {
		return directDeliveryHop{}, false
	}
	return hop, true
}

func (b *Broker) deliveryNow() time.Time {
	if b.deps.Now != nil {
		return b.deps.Now()
	}
	return time.Now()
}

// redirectOriginal runs after the scoped grant (or single-use delivery hop)
// and viewer policy checks.
func (b *Broker) redirectOriginal(w http.ResponseWriter, r *http.Request, s *brokerSession, isDirectHop bool) bool {
	switch s.public.Protocol {
	case "vela", "jellyfin", "emby":
	default:
		return false
	}
	if r.Method != http.MethodGet || s.format != frontend.StreamDirect || s.live || s.public.Purpose == "preview" ||
		s.decision.Kind != core.DecisionDirectPlay || s.decision.Reason == "original_runtime" {
		return false
	}
	if requestHeaderCredential(r) {
		core.NoteMediaRelay(b.deps.Playback, s.playID, "this request uses account headers")
		return false
	}
	if requestConditionalHeader(r) {
		return false
	}
	if ranges := r.Header.Values("Range"); len(ranges) > 0 && (len(ranges) != 1 || !directByteRange.MatchString(ranges[0])) {
		return false
	}
	if s.public.Protocol != "vela" && caps.NeedsSameOriginMedia(s.caps, r.Header.Get("Sec-Fetch-Mode")) {
		core.NoteMediaRelay(b.deps.Playback, s.playID, "this app requires media from Ether")
		return false
	}
	deliverer, ok := b.deps.Playback.(core.MediaRedirector)
	if !ok {
		return false
	}
	if !isDirectHop {
		prefix := directHopPrefix(r, s)
		if prefix != "" {
			if _, ok := deliverer.MediaRedirect(r.Context(), s.playID, s.caps.Remote, true, r.Header.Get("Range")); !ok {
				return false
			}
			hopToken := b.deliveryHops.mint(b.deliveryNow(), s.public.ID, s.public.Protocol, s.public.ViewerID, s.playID)
			if hopToken == "" {
				return false
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Location", prefix+hopToken+"/file")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return true
		}
		wire, err := url.ParseRequestURI(wireURI(r))
		if s.public.Protocol != "vela" || err != nil || requestQueryCredential(wire) || requestCarriesGrant(r, s) {
			return false
		}
	} else if requestCarriesGrant(r, s) {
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

// A relative hop preserves the mount and drops the credential-bearing path
// and query before the player goes off-origin. Only known wire routes can mint
// these hops; internal rewrites must never be used as the base URL.
func directHopPrefix(r *http.Request, s *brokerSession) string {
	if requestCarriesGrantPath(r, s) {
		return "../direct/"
	}
	if s.public.Protocol != "jellyfin" && s.public.Protocol != "emby" {
		return ""
	}
	wire, ok := wirePath(r)
	if !ok || wire != path.Clean(wire) {
		return ""
	}
	parts := strings.Split(strings.ToLower(wire), "/")
	n := len(parts)
	target := "sessions/media/" + s.public.ID + "/direct/"
	if n >= 4 && parts[n-3] == "videos" && (parts[n-1] == "stream" || strings.HasPrefix(parts[n-1], "stream.")) {
		return "../../" + target
	}
	if n >= 5 && parts[n-4] == "sessions" && parts[n-3] == "lazy" && parts[n-1] == "file" {
		return "../../../" + target
	}
	return ""
}

func requestHeaderCredential(r *http.Request) bool {
	for _, header := range []string{"Authorization", "Cookie", "X-Emby-Authorization", "X-Emby-Token", "X-MediaBrowser-Token", "X-Plex-Token"} {
		if len(r.Header.Values(header)) > 0 {
			return true
		}
	}
	return false
}

func requestConditionalHeader(r *http.Request) bool {
	for _, header := range []string{"If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		if len(r.Header.Values(header)) > 0 {
			return true
		}
	}
	return false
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

func wireURI(r *http.Request) string {
	if r.RequestURI != "" {
		return r.RequestURI
	}
	if r.URL != nil {
		return r.URL.RequestURI()
	}
	return ""
}

func wirePath(r *http.Request) (string, bool) {
	if r.RequestURI != "" {
		u, err := url.ParseRequestURI(r.RequestURI)
		if err != nil || u.Path == "" {
			return "", false
		}
		return u.Path, true
	}
	if r.URL == nil || r.URL.Path == "" {
		return "", false
	}
	return r.URL.Path, true
}

// requestCarriesGrantPath reports whether the client's wire path ends with
// /sessions/media/{id}/{grant}/file so a relative ../direct/{hop}/file redirect
// resolves cleanly on root, /jellyfin, /emby, and reverse-proxy subpaths.
func requestCarriesGrantPath(r *http.Request, s *brokerSession) bool {
	if s.grant == "" || r.URL == nil {
		return false
	}
	suffix := "/sessions/media/" + s.public.ID + "/" + s.grant + "/file"
	if r.URL.Path != suffix {
		return false
	}
	wp, ok := wirePath(r)
	return ok && strings.HasSuffix(wp, suffix)
}

// requestCarriesGrant reports whether the client's wire URI contains s.grant
// in any form (fail-closed on unescape failure).
func requestCarriesGrant(r *http.Request, s *brokerSession) bool {
	if s.grant == "" {
		return false
	}
	raw := wireURI(r)
	if raw == "" {
		return false
	}
	if strings.Contains(raw, s.grant) {
		return true
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return true
	}
	return strings.Contains(decoded, s.grant)
}
