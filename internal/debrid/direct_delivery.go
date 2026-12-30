package debrid

import (
	"net/url"
	"slices"
	"strings"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/egress"
)

// MediaRelayReason says why this file is not handed to a player.
func (s *httpSource) MediaRelayReason() string {
	s.f.mu.Lock()
	p := s.f.pl
	s.f.mu.Unlock()
	switch p.Kind {
	case config.DebridTorBox:
		if linkCarriesCredential(p) {
			return "This TorBox link contains the account's key, so it plays through Ether."
		}
	case config.DebridRealDebrid, config.DebridAllDebrid, config.DebridPremiumize:
		if linkCarriesCredential(p) {
			label, _ := kindLabel(p.Kind)
			return "This " + label + " link carries a key or token, so it plays through Ether."
		}
	case config.DebridDebrider:
		return "Debrider's download link carries the account's API key"
	case config.DebridOffcloud:
		return "Offcloud's download link also opens the other files of the download"
	case config.DebridDebridLink, config.DebridTorrin, config.DebridEasyDebrid:
		label, _ := kindLabel(p.Kind)
		return "Ether cannot tell that " + label + "'s download link opens only this file"
	}
	return ""
}

// linkCarriesCredential reports a link with a token or key parameter, whatever
// its value: it may open more than this one file. TorBoxTokenHost marks a link
// whose token Ether took out and puts back on its own requests.
func linkCarriesCredential(p Payload) bool {
	if p.TorBoxTokenHost != "" {
		return true
	}
	u, err := url.Parse(p.URL)
	if err != nil {
		return true
	}
	for field := range strings.SplitSeq(u.RawQuery, "&") {
		name, _, _ := strings.Cut(field, "=")
		name, err := url.QueryUnescape(name)
		if err != nil || slices.ContainsFunc([]string{"token", "apikey", "api_key"}, func(key string) bool {
			return strings.EqualFold(name, key)
		}) {
			return true
		}
	}
	return false
}

// DirectURL implements core.DirectURLSource. The link is the file's current
// route and must still be fresh by the engine's own margin: an expired
// signature is worse for a client than a relayed read, because a player has no
// way to ask Ether for a new one.
func (s *httpSource) DirectURL() (core.DirectSourceLink, bool) {
	f := s.f
	f.mu.Lock()
	p, unavailable := f.pl, f.closed || f.expiredGen == f.gen
	f.mu.Unlock()
	if unavailable || !directKind(p) || (!p.IsDirect() && p.Provider == "") || p.OnReplayEdge || p.Zip != nil || !f.e.svc.fresh(p) {
		return core.DirectSourceLink{}, false
	}
	if p.directUnresolved || p.DirectRedirectUnsafe || !f.e.svc.safeProviderPayloadLinks(p) {
		return core.DirectSourceLink{}, false
	}
	dest, err := url.Parse(p.URL)
	if err != nil || dest.Scheme != "https" || dest.Host == "" || dest.User != nil {
		return core.DirectSourceLink{}, false
	}
	if p.IsDirect() {
		if !strings.HasPrefix(p.Link, "https://") || dest.ForceQuery || dest.RawQuery != "" || dest.Fragment != "" || strings.Contains(p.URL, "#") {
			return core.DirectSourceLink{}, false
		}
		initial, err := url.Parse(p.Link)
		if err != nil || initial.Host == "" {
			return core.DirectSourceLink{}, false
		}
		if proxy, _, err := egress.Current().Connection(egress.CapStremio, initial, false); err != nil || proxy != "" {
			return core.DirectSourceLink{}, false
		}
	}
	cached := f.nblocks > 0 && f.present(0)
	kind := p.Kind
	if p.IsDirect() {
		kind = ""
	}
	return core.DirectSourceLink{URL: p.URL, Provider: payloadOrigin(p), DebridKind: kind, Edge: dest.Hostname(),
		Expires: p.Expires, Addon: p.IsDirect(), CachedHead: cached}, true
}

// directKind reports whether the provider vouches that a player can fetch the
// link unaided.
func directKind(p Payload) bool {
	switch p.Kind {
	case KindHTTP:
		return p.PlainAddonStream && !p.MediaLink && !p.PluginStream && p.StreamProvider == "" && len(p.Headers) == 0
	case config.DebridDebridge:
		return p.Redirectable
	}
	return slices.Contains(config.DebridDirectLinkKinds, p.Kind) && !linkCarriesCredential(p)
}
