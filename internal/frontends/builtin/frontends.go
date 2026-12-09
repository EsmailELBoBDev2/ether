// Package builtin declares the front ends registered by Ether.
package builtin

import (
	"errors"
	"path"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/arrdownload"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontends/dlna"
	"github.com/braedonsaunders/ether/internal/frontends/m3u"
	"github.com/braedonsaunders/ether/internal/frontends/mediabrowser"
	"github.com/braedonsaunders/ether/internal/frontends/plex"
	"github.com/braedonsaunders/ether/internal/frontends/silo"
	"github.com/braedonsaunders/ether/internal/frontends/stremio"
	"github.com/braedonsaunders/ether/internal/frontends/vela"
	"github.com/braedonsaunders/ether/internal/frontends/webdav"
	"github.com/braedonsaunders/ether/internal/frontends/xtream"
)

type Frontend interface {
	frontend.Frontend
	ReservedPaths() []string
}

type Config struct {
	Plex      plex.Frontend
	Vela      vela.Frontend
	MachineID string
	Version   string
}

// Frontends is used for runtime registration and for path validation before
// any front ends are mounted, including when an owner has disabled one.
func Frontends(cfg Config) []Frontend {
	return []Frontend{
		cfg.Plex,
		mediabrowser.Jellyfin{MachineID: cfg.MachineID},
		mediabrowser.Emby{MachineID: cfg.MachineID},
		silo.Frontend{MachineID: cfg.MachineID, Version: cfg.Version},
		cfg.Vela,
		stremio.Frontend{},
		webdav.Frontend{},
		dlna.Frontend{MachineID: cfg.MachineID},
		xtream.Frontend{},
		m3u.Frontend{},
	}
}

const ConsolePath = "/ether"

var consoleDiscoveryPaths = [...]string{
	"/.well-known/oauth-protected-resource",
	"/.well-known/oauth-protected-resource/ether/mcp",
	"/.well-known/oauth-authorization-server",
}

func ConsoleDiscoveryPaths() []string { return consoleDiscoveryPaths[:] }

var reservedPaths = sync.OnceValue(func() map[string]struct{} {
	result := map[string]struct{}{
		ConsolePath: {},
		strings.TrimSuffix(arrdownload.Prefix, "/"): {},
	}
	for _, discovery := range consoleDiscoveryPaths {
		result[discovery] = struct{}{}
	}
	for _, f := range Frontends(Config{}) {
		for _, prefix := range f.ReservedPaths() {
			if prefix != "/" {
				result[strings.ToLower(prefix)] = struct{}{}
			}
		}
	}
	return result
})

// ValidateAdapterPrefix checks the path the adapter will claim on a listener.
func ValidateAdapterPrefix(prefix string) error {
	prefix = strings.TrimSuffix(prefix, "/")
	if !strings.HasPrefix(prefix, "/") || path.Clean(prefix) != prefix || prefix == "/" {
		return errors.New("choose a path below the server address, such as /opds")
	}
	prefix = strings.ToLower(prefix)
	for reserved := range reservedPaths() {
		if prefix == reserved || strings.HasPrefix(prefix, reserved+"/") || strings.HasPrefix(reserved, prefix+"/") {
			return errors.New("choose a path that does not overlap a built-in app path")
		}
	}
	return nil
}
