package egress

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
)

type proxyDNSKey struct{}

var proxyDNSLogger atomic.Pointer[slog.Logger]
var proxyDNSLogged [CapPlexTV + 1]sync.Once

// SelectGuardedProxy returns the proxy and, for an explicitly configured
// source route, the category whose DNS the proxy can resolve. Ambient
// proxies and caller-supplied selectors keep the guard's address pinning.
func SelectGuardedProxy(req *http.Request, selectProxy func(*http.Request) (*url.URL, error)) (*url.URL, Capability, error) {
	var route Capability
	ctx := context.WithValue(req.Context(), proxyDNSKey{}, &route)
	proxy, err := selectProxy(req.WithContext(ctx))
	return proxy, route, err
}

func reportProxyDNS(req *http.Request, proxy *url.URL, cap Capability) {
	if req == nil || req.URL == nil {
		return
	}
	switch cap {
	case CapDebrid, CapIndexers, CapUsenet, CapStremio, CapPlugins, CapLiveTV:
	default:
		return
	}
	if route, ok := req.Context().Value(proxyDNSKey{}).(*Capability); ok {
		*route = cap
		return
	}
	if proxy != nil {
		LogProxyDNS(cap, req.URL.Hostname())
	}
}

// LogProxyDNS records the resolver location once per source category.
func LogProxyDNS(cap Capability, host string) {
	if host == "" || net.ParseIP(host) != nil {
		return
	}
	var category string
	switch cap {
	case CapDebrid:
		category = "debrid"
	case CapIndexers:
		category = "indexers"
	case CapUsenet:
		category = "usenet"
	case CapStremio:
		category = "stremio"
	case CapPlugins:
		category = "plugins"
	case CapLiveTV:
		category = "liveTV"
	default:
		return
	}
	if log := proxyDNSLogger.Load(); log != nil {
		proxyDNSLogged[cap].Do(func() {
			log.Info("DNS is resolved by the outbound proxy", "category", category)
		})
	}
}
