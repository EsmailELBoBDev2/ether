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
	"github.com/braedonsaunders/ether/internal/frontends/plex"
	"github.com/braedonsaunders/ether/internal/hoststat"
	"github.com/braedonsaunders/ether/internal/perftrace"
)

var smallCatalogueHost = sync.OnceValue(func() bool {
	capacity := hoststat.ResolveMemoryCapacity("", hoststat.PhysicalMemory()).Effective()
	return capacity > 0 && capacity <= 2<<30
})

// Main and shared mounts construct observation wrappers per request.
var smallHostHomeWorkers = make(chan struct{}, 3)

func smallHostHomeRoute(surface string, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch surface {
	case "jellyfin", "emby":
		path := mediaBrowserCataloguePath(surface, r.URL.Path)
		return mediaBrowserLatestPath(path) || path == "userviews" ||
			strings.HasPrefix(path, "users/") && strings.HasSuffix(path, "/views")
	case "plex":
		switch r.URL.Path {
		case "/hubs", "/hubs/promoted", "/hubs/search", "/hubs/search/voice",
			"/library/sections", "/library/sections/all", "/search", "/library/search":
			return true
		}
		section, ok := strings.CutPrefix(r.URL.Path, "/hubs/sections/")
		return ok && section != "" &&
			(!strings.Contains(section, "/") || strings.Count(section, "/") == 1 && strings.HasSuffix(section, "/promoted"))
	}
	return false
}

// Give an exact response a short chance to complete. A single admitted
// request can continue long enough to publish to the protocol's existing
// caches, even if its client has already received a partial page. Slots
// follow actual handler exit, including any uninterruptible SQLite call.
func smallHostHomeHandler(surface string, next http.Handler) http.Handler {
	const responseBudget = 3 * time.Second
	const refreshBudget = 30 * time.Second
	timed := http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case smallHostHomeWorkers <- struct{}{}:
			defer func() { <-smallHostHomeWorkers }()
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), refreshBudget)
		defer cancel()
		ctx = core.WithSmallHostHomeRead(ctx)
		// The response observer can finish while the refresh still renders.
		ctx = perftrace.WithRequest(ctx, nil)
		next.ServeHTTP(w, r.WithContext(ctx))
	}), responseBudget, "")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var partial atomic.Pointer[[]byte]
		ctx := frontend.WithHomePartial(r.Context(), func(body []byte) { partial.Store(&body) })
		timed.ServeHTTP(&homeFallbackWriter{ResponseWriter: w, request: r, surface: surface, partial: &partial}, r.WithContext(ctx))
	})
}

type homeFallbackWriter struct {
	http.ResponseWriter
	request  *http.Request
	surface  string
	partial  *atomic.Pointer[[]byte]
	replaced bool
}

func (w *homeFallbackWriter) WriteHeader(code int) {
	if code != http.StatusServiceUnavailable && code != http.StatusGatewayTimeout {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.replaced = true
	h := w.Header()
	for _, name := range []string{"Content-Length", "Content-Encoding", "Retry-After", "X-Ether-Media-Error",
		"X-Plex-Container-Start", "X-Plex-Container-Total-Size", "X-Plex-Content-Original-Length"} {
		h.Del(name)
	}
	h.Set("Cache-Control", "no-store")
	if w.surface == "plex" {
		plex.WritePartialHome(w.ResponseWriter, w.request)
		return
	}
	body := []byte(`{"Items":[],"TotalRecordCount":0}`)
	if mediaBrowserLatestPath(mediaBrowserCataloguePath(w.surface, w.request.URL.Path)) {
		body = []byte("[]")
	} else if w.surface == "jellyfin" {
		body = []byte(`{"Items":[],"TotalRecordCount":0,"StartIndex":0}`)
	}
	if partial := w.partial.Load(); partial != nil {
		body = *partial
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.ResponseWriter.WriteHeader(http.StatusOK)
	if w.request.Method != http.MethodHead {
		_, _ = w.ResponseWriter.Write(body)
	}
}

func (w *homeFallbackWriter) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
