package config

import (
	"fmt"
	"sync/atomic"
)

type DebridKindPolicyError struct {
	Index int
	Kind  string
}

func (e *DebridKindPolicyError) Field() string {
	return fmt.Sprintf("debrid.providers[%d].kind", e.Index)
}

func (e *DebridKindPolicyError) Error() string {
	return fmt.Sprintf("debrid provider kind %q is not allowed by operator policy", e.Kind)
}

// Debrid kinds (DebridProvider.Kind).
const (
	DebridRealDebrid = "realdebrid"
	DebridTorBox     = "torbox"
	DebridAllDebrid  = "alldebrid"
	DebridPremiumize = "premiumize"
	DebridDebridLink = "debridlink"
	DebridOffcloud   = "offcloud"
	DebridDebridge   = "debridge"
)

// DebridKinds lists the supported debrid services.
var DebridKinds = []string{DebridRealDebrid, DebridTorBox, DebridAllDebrid, DebridPremiumize, DebridDebridLink, DebridOffcloud, DebridDebridge}

// debridKindAllowedFn is the operator-policy hook for debrid provider
// kinds. Nil (the default) allows every registered kind. A policy layer
// may install an allowlist with SetDebridKindAllowedFunc; construction of
// a disallowed provider then fails like an unknown kind, so a saved
// account of that kind simply never serves.
var debridKindAllowedFn atomic.Pointer[func(string) bool]

// SetDebridKindAllowedFunc installs the debrid-kind allowlist hook.
// Passing nil restores the default (all kinds allowed).
func SetDebridKindAllowedFunc(f func(kind string) bool) {
	if f == nil {
		debridKindAllowedFn.Store(nil)
		return
	}
	debridKindAllowedFn.Store(&f)
}

// DebridKindAllowed reports whether kind may be used. Every kind is
// allowed until an operator policy installs a hook.
func DebridKindAllowed(kind string) bool {
	f := debridKindAllowedFn.Load()
	return f == nil || (*f)(kind)
}

// Debrid configures owner-supplied debrid accounts. Torrent releases from
// Torznab indexers are added to a debrid service that already holds them
// and streamed over HTTPS range requests; nothing is downloaded locally.
type Debrid struct {
	Providers []DebridProvider `json:"providers"`
	// CachedOnly accepts a torrent only when a provider can serve it
	// instantly. When false, an uncached torrent is left on the account to
	// download and the release is skipped for now; playback never waits.
	CachedOnly bool `json:"cachedOnly"`
	// RemoveUncached deletes torrents Ether added that turned out not to be
	// cached, keeping the owner's account clean (CachedOnly only).
	RemoveUncached bool `json:"removeUncached"`
	// ChunkBytes caps one HTTP range request (0 = 8 MiB). Requests start
	// small for a fast first byte and grow towards this size.
	ChunkBytes int64 `json:"chunkBytes,omitempty"`
	// ReadAheadChunks fixes the sequential read-ahead window in chunks
	// (0 = adaptive to measured throughput; negative disables read-ahead).
	ReadAheadChunks int `json:"readAheadChunks,omitempty"`
	// MaxConnections caps concurrent range requests per open file (0 = 4).
	MaxConnections int `json:"maxConnections,omitempty"`
}

// DebridProvider is one debrid account.
type DebridProvider struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"` // a config.DebridKinds value
	APIKey string `json:"apiKey"`
	// BaseURL overrides the service endpoint. Only kinds that run against
	// an operator-chosen endpoint (debridge) read it; other kinds ignore it.
	BaseURL  string `json:"baseUrl,omitempty"`
	Priority int    `json:"priority"` // lower is tried first
	Enabled  bool   `json:"enabled"`
	// ThroughputMbps overrides estimated account capacity (0 measures it).
	ThroughputMbps uint `json:"throughputMbps,omitempty"`
}

// EnabledProviders reports whether any provider is enabled with a key.
func (d Debrid) EnabledProviders() bool {
	for _, p := range d.Providers {
		if p.Enabled && p.APIKey != "" {
			return true
		}
	}
	return false
}
