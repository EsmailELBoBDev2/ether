package debrid

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/braedonsaunders/ether/internal/safefetch"
)

// builtInAPIHost is the allowlist for fixed provider API endpoints. Debridge
// has no fixed endpoint: its address is configured by the owner or operator.
func builtInAPIHost(kind string) string {
	switch kind {
	case "premiumize":
		return "www.premiumize.me"
	case "realdebrid":
		return "api.real-debrid.com"
	case "alldebrid":
		return "api.alldebrid.com"
	case "torbox":
		return "api.torbox.app"
	case "debridlink":
		return "debrid-link.com"
	case "offcloud":
		return "offcloud.com"
	case "torrin":
		return "api.torrin.app"
	default:
		return ""
	}
}

// providerIssuedURL is called only with a URL returned by Acquire or Link.
// Plugin providers, replacements with an injected HTTP client, and arbitrary
// payload URLs cannot grant proxy DNS access to a media origin.
func providerIssuedURL(provider Provider, rawURL string) string {
	var opts ProviderOptions
	switch p := provider.(type) {
	case *premiumize:
		opts = p.opts
	case *realDebrid:
		opts = p.opts
	case *allDebrid:
		opts = p.opts
	case *torBox:
		opts = p.opts
	case *debridLink:
		opts = p.opts
	case *offcloud:
		opts = p.opts
	case *torrin:
		opts = p.opts
	case *debridge:
		opts = p.opts
	default:
		return ""
	}
	if opts.customAPIClient {
		return ""
	}
	base, err := url.Parse(opts.BaseURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil {
		return ""
	}
	kind := provider.Kind()
	if kind == "debridge" || ((base.Port() == "" || base.Port() == "443") &&
		strings.EqualFold(base.Hostname(), builtInAPIHost(kind))) {
		return rawURL
	}
	return ""
}

func withProviderProxyDNS(ctx context.Context, approved, target string) context.Context {
	if approved == target {
		return safefetch.WithProxyDNSOrigin(ctx, approved)
	}
	return ctx
}

func providerLinkMAC(key []byte, p Payload) []byte {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%q %q %q", p.Provider, p.Kind, p.URL)
	return mac.Sum(nil)
}

func (s *Service) attestProviderLink(provider Provider, p *Payload) {
	p.ProviderLinkProof = ""
	if len(s.opts.ProviderLinkKey) != 0 && providerIssuedURL(provider, p.URL) != "" {
		p.ProviderLinkProof = hex.EncodeToString(providerLinkMAC(s.opts.ProviderLinkKey, *p))
	}
}

func (s *Service) withProviderLinkDNS(ctx context.Context, p Payload, target string) context.Context {
	if s == nil || len(s.opts.ProviderLinkKey) == 0 || p.URL != target || p.ProviderLinkProof == "" {
		return ctx
	}
	proof, err := hex.DecodeString(p.ProviderLinkProof)
	if err != nil || !hmac.Equal(proof, providerLinkMAC(s.opts.ProviderLinkKey, p)) {
		return ctx
	}
	return safefetch.WithProxyDNSOrigin(ctx, p.URL)
}
