package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/store"
	"golang.org/x/sync/semaphore"
)

// Leave time to encode a response if the queue stays full.
const admissionResponseMargin = 250 * time.Millisecond

// Only buffer finite catalogue responses. Playback, exports and event streams
// need to keep writing as data arrives and have their own deadlines.
func catalogueDeadline(surface string, next http.Handler, admission, sqliteAdmission *semaphore.Weighted) http.Handler {
	budget := 15 * time.Second
	if surface == "console" {
		// The preview may wait for the viewer's first personalization model.
		budget = 45 * time.Second
	}
	queued := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if admission != nil {
			perftrace.CataloguePhase(r.Context(), "admission")
			// Let queued requests use the catalogue deadline, with time
			// left to write a response if the queue stays full.
			deadline, _ := r.Context().Deadline()
			wait, cancel := context.WithDeadline(r.Context(), deadline.Add(-admissionResponseMargin))
			err := admission.Acquire(wait, 1)
			cancel()
			if err != nil {
				perftrace.CataloguePhase(r.Context(), "admission_timeout")
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
			// Release when the handler actually exits, including after a timeout.
			defer admission.Release(1)
		}
		if surface != "console" {
			r = r.WithContext(store.WithCatalogueRead(r.Context()))
		}
		perftrace.CataloguePhase(r.Context(), "handler")
		if sqliteAdmission != nil {
			deadline, _ := r.Context().Deadline()
			wait, cancel := context.WithDeadline(r.Context(), deadline.Add(-admissionResponseMargin))
			lease := &catalogueReadLease{gate: sqliteAdmission, wait: wait, cancel: cancel}
			defer lease.close()
			r = r.WithContext(store.WithCatalogueReadAdmission(r.Context(), lease.acquire))
		}
		next.ServeHTTP(w, r)
	})
	bounded := http.TimeoutHandler(queued, budget, http.StatusText(http.StatusGatewayTimeout))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalogueDeadlineRoute(surface, r) {
			ctx, cancel := context.WithTimeout(r.Context(), budget)
			defer cancel()
			bounded.ServeHTTP(w, r.WithContext(ctx))
			if outcome, ok := ctx.Value(catalogueOutcomeKey{}).(*catalogueOutcome); ok {
				switch {
				case errors.Is(ctx.Err(), context.DeadlineExceeded):
					outcome.reason = "catalogue_deadline"
				case errors.Is(ctx.Err(), context.Canceled):
					outcome.reason = "request_canceled"
				}
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

// A SQLite request takes one slot on its first uncached catalogue read and
// shares it across follow-up reads. The handler owns the slot until it exits.
type catalogueReadLease struct {
	gate         *semaphore.Weighted
	wait         context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	held, closed bool
}

func (l *catalogueReadLease) acquire(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held || l.closed {
		return ctx.Err()
	}
	wait, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(l.wait, cancel)
	defer stop()
	defer cancel()
	if err := l.wait.Err(); err != nil {
		return err
	}
	perftrace.CataloguePhase(ctx, "admission")
	err := l.gate.Acquire(wait, 1)
	if err != nil {
		perftrace.CataloguePhase(ctx, "admission_timeout")
		return err
	}
	l.held = true
	perftrace.CataloguePhase(ctx, "handler")
	return nil
}

func (l *catalogueReadLease) close() {
	l.cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.held {
		l.gate.Release(1)
		l.held = false
	}
}

func catalogueDeadlineRoute(surface string, r *http.Request) bool {
	path := r.URL.Path
	if surface == "console" {
		return r.Method == http.MethodPost && strings.HasPrefix(path, "/ether/api/pages/") && strings.HasSuffix(path, "/preview")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch surface {
	case "plex":
		return path == "/library/sections" || strings.HasPrefix(path, "/library/sections/") ||
			path == "/hubs" || strings.HasPrefix(path, "/hubs/") ||
			(strings.HasPrefix(path, "/library/metadata/") && (strings.HasSuffix(path, "/children") || strings.HasSuffix(path, "/allLeaves")))
	case "jellyfin", "emby":
		path = strings.TrimPrefix(strings.ToLower(path), "/"+surface+"/")
		path = strings.TrimPrefix(path, "/")
		return path == "userviews" || path == "items" || path == "items/latest" ||
			path == "items/resume" || path == "useritems/resume" || path == "shows/nextup" ||
			(strings.HasPrefix(path, "shows/") && (strings.HasSuffix(path, "/seasons") || strings.HasSuffix(path, "/episodes"))) ||
			(strings.HasPrefix(path, "users/") && (strings.HasSuffix(path, "/items") || strings.HasSuffix(path, "/views") ||
				strings.HasSuffix(path, "/items/latest") || strings.HasSuffix(path, "/items/resume")))
	case "silo":
		path = strings.TrimPrefix(path, "/silo")
		return path == "/api/v2/catalog" || path == "/api/v2/user/libraries" ||
			path == "/api/v2/home/sections" || strings.HasPrefix(path, "/api/v2/home/sections/") ||
			strings.HasPrefix(path, "/api/v2/library/") || strings.HasPrefix(path, "/api/v2/catalog/series/")
	case "vela":
		path = strings.TrimPrefix(path, "/vela/v0")
		return path == "/bootstrap" || path == "/libraries" || strings.HasPrefix(path, "/libraries/") ||
			path == "/rows" || strings.HasPrefix(path, "/rows/") ||
			(strings.HasPrefix(path, "/titles/") && strings.HasSuffix(path, "/children"))
	case "stremio":
		// The first component after the mount is the credential.
		_, resource, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(path, "/stremio/"), "/"), "/")
		return strings.HasPrefix(resource, "catalog/")
	case "xtream":
		return strings.TrimPrefix(path, "/xtream") == "/player_api.php"
	}
	return false
}
