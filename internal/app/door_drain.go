package app

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// Readiness changes before the address moves. Keep the private listener and
// the public handlers working during that interval. Every request uses the
// normal authenticated owner hop, including a POST with its original body.
type doorDrain struct {
	active atomic.Bool
	once   sync.Once
	target string
	until  time.Time
}

func (a *App) beginDoorDrain() {
	if a.plays == nil {
		return
	}
	a.plays.BeginDrain()
	a.doorDrain.active.Store(true)
	a.doorDrain.once.Do(func() {
		a.draining.Store(true)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		nodes, err := a.cluster.Nodes(ctx)
		if err != nil {
			return
		}
		self := a.cluster.Self().ID
		for _, n := range nodes {
			if n.ID == self || !n.Live || n.Draining || !n.Caps.PlayTakeover || n.InternalAddress == "" || !n.RemoteCompatible(1) {
				continue
			}
			if a.doorDrain.target == "" || n.ID < a.doorDrain.target {
				a.doorDrain.target = n.ID
			}
		}
		if a.doorDrain.target == "" {
			return
		}
		a.doorDrain.until = time.Now().Add(6 * time.Second)
		if err := a.plays.Release(ctx); err != nil {
			a.log.Warn("release playback leases", "error", err)
		}
	})
}

func (a *App) carryDuringDrain(protocol frontend.Protocol, w http.ResponseWriter, r *http.Request) bool {
	if !a.doorDrain.active.Load() || r.Header.Get(core.DeliveryHopHeader) != "" {
		return false
	}
	switch protocol {
	case "plex", "jellyfin", "emby", "silo", "vela":
	default:
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/ether/") {
		return false
	}
	a.beginDoorDrain()
	target := a.doorDrain.target
	if target == "" {
		return false
	}
	if err := a.forwardSessionRequest(w, r, target, "drain-"+string(protocol), protocol); err != nil {
		// Forwarding may have consumed the body. Never retry a POST locally.
		if r.Body == nil || r.Body == http.NoBody {
			return false
		}
		http.Error(w, "Playback server unavailable", http.StatusServiceUnavailable)
	}
	return true
}
