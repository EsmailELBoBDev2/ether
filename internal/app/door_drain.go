package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// Readiness changes before the address moves. Keep the private listener and
// the public handlers working during that interval. A request that starts a
// play, or names one this server gave up, takes the normal authenticated owner
// hop to a server that stays, a POST with its original body. Everything else
// this server answers itself until it ends.
type doorDrain struct {
	active atomic.Bool
	once   sync.Once
	target string
	until  time.Time
	// released are the plays this server gave up. once guards its writing.
	released map[string]bool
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
		released, err := a.plays.Release(ctx)
		if err != nil {
			a.log.Warn("release playback leases", "error", err)
		}
		a.doorDrain.released = make(map[string]bool, len(released))
		for _, id := range released {
			a.doorDrain.released[id] = true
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
	// A play is counted by its own ID; a new one only by the server-wide limit.
	play := namedPlay(r, a.doorDrain.released)
	if play == "" && !startsPlay(protocol, r) {
		return false
	}
	if err := a.forwardSessionRequest(w, r, target, play, protocol); err != nil {
		// Forwarding may have consumed the body. Never retry a POST locally.
		if r.Body == nil || r.Body == http.NoBody {
			return false
		}
		http.Error(w, "Playback server unavailable", http.StatusServiceUnavailable)
	}
	return true
}

// startsPlay is a request with which an app of that protocol opens a new play.
func startsPlay(protocol frontend.Protocol, r *http.Request) bool {
	p := strings.ToLower(r.URL.Path)
	post := r.Method == http.MethodPost
	switch protocol {
	case "vela":
		return post && (strings.HasSuffix(p, "/vela/v0/playback") || strings.HasSuffix(p, "/live/play"))
	case "silo":
		return post && strings.HasSuffix(p, "/api/v2/playback/start")
	case "jellyfin", "emby":
		return strings.HasSuffix(p, "/playbackinfo") || strings.HasSuffix(p, "/livestreams/open")
	case "plex":
		return strings.Contains(p, "/transcode/universal/decision") || strings.Contains(p, "/transcode/universal/start") || strings.HasSuffix(p, "/tune")
	}
	return false
}

// namedPlay is the first of plays that r names, in its address or in a command's
// body, which stays there to be read again. Every app names its play in one of
// the two.
func namedPlay(r *http.Request, plays map[string]bool) string {
	if len(plays) == 0 {
		return ""
	}
	named := func(text string) string {
		for _, word := range strings.FieldsFunc(text, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.')
		}) {
			if plays[word] {
				return word
			}
		}
		return ""
	}
	if id := named(r.URL.Path + "?" + r.URL.RawQuery); id != "" {
		return id
	}
	if r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return ""
	}
	const commandLimit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(r.Body, commandLimit))
	var rest io.Reader = r.Body
	if err != nil {
		rest = failedRead{err}
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), rest), r.Body}
	return named(string(body))
}

// failedRead keeps a body's read error for the handler that reads it next.
type failedRead struct{ err error }

func (f failedRead) Read([]byte) (int, error) { return 0, f.err }
