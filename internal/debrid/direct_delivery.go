package debrid

// Direct delivery: handing a client the provider's own link for a file instead
// of streaming its bytes through Ether (core.DirectURLSource).
//
// Two shapes qualify: a provider-issued TorBox HTTPS link, and a Debridge
// HTTPS link that Debridge marked redirectable (never a slate: a transient
// answer is an error before any link exists). Either must stand on the route
// the file was minted onto. A direct HTTP stream is read
// through a safefetch guard with the addon's own request headers, and a plugin
// provider mints its URL for Ether's client — neither promises a player can
// fetch it unaided. A replay edge is excluded deliberately: Ether reads that
// route with redirects refused (the replayRead branch in engine.go), so handing
// it to a player would send it to a host Ether itself refuses to follow, and
// answer a Range in coordinates nobody mapped.

import (
	"net/url"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
)

// DirectURL implements core.DirectURLSource. The link is the file's current
// route and must still be fresh by the engine's own margin: an expired
// signature is worse for a client than a relayed read, because a player has no
// way to ask Ether for a new one.
func (s *httpSource) DirectURL() (core.DirectSourceLink, bool) {
	f := s.f
	f.mu.Lock()
	p, unavailable := f.pl, f.closed || f.expiredGen == f.gen
	f.mu.Unlock()
	if unavailable || !directKind(p) || p.Provider == "" || p.OnReplayEdge || p.Zip != nil || !f.e.svc.fresh(p) {
		return core.DirectSourceLink{}, false
	}
	dest, err := url.Parse(p.URL)
	if err != nil || dest.Scheme != "https" || dest.Host == "" || dest.User != nil {
		return core.DirectSourceLink{}, false
	}
	// The URL travels as the provider wrote it: re-encoding a signed link risks
	// something and buys nothing. Edge is for the log, which must not carry the
	// signature.
	return core.DirectSourceLink{URL: p.URL, Provider: s.Origin(), Edge: dest.Host, Expires: p.Expires}, true
}

// directKind reports whether the provider vouches that a player can fetch the
// link unaided.
func directKind(p Payload) bool {
	switch p.Kind {
	case config.DebridTorBox:
		return true
	case config.DebridDebridge:
		return p.Redirectable
	}
	return false
}
