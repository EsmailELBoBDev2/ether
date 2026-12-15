package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/store"
	"golang.org/x/sync/semaphore"
)

// Leave time to encode a response if the queue stays full.
const admissionResponseMargin = 250 * time.Millisecond

// Only buffer finite catalogue responses. Playback, exports and event streams
// need to keep writing as data arrives and have their own deadlines.
func catalogueDeadline(surface string, next http.Handler, admission, sqliteBulkAdmission *semaphore.Weighted, sqliteReadGate *store.CatalogueReadGate) http.Handler {
	budget := 15 * time.Second
	if surface == "console" {
		// The preview may wait for the viewer's first personalization model.
		budget = 45 * time.Second
	}
	queued := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate := admission
		if sqliteReadGate != nil {
			r = r.WithContext(sqliteReadGate.Context(r.Context()))
			if surface == "jellyfin" && mediaBrowserCataloguePath(surface, r.URL.Path) == "items" {
				// Bound concurrent listing handlers for their non-catalogue
				// work. SQL checkouts share the interactive pool.
				gate = sqliteBulkAdmission
				r = r.WithContext(store.WithBulkCatalogueRead(r.Context()))
			}
		}
		if gate != nil {
			perftrace.CataloguePhase(r.Context(), "admission")
			// Let queued requests use the catalogue deadline, with time
			// left to write a response if the queue stays full.
			deadline, _ := r.Context().Deadline()
			wait, cancel := context.WithDeadline(r.Context(), deadline.Add(-admissionResponseMargin))
			err := gate.Acquire(wait, 1)
			cancel()
			if err != nil {
				perftrace.CataloguePhase(r.Context(), "admission_timeout")
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
			// Release when the handler actually exits, including after a timeout.
			defer gate.Release(1)
		}
		if surface != "console" {
			r = r.WithContext(store.WithCatalogueRead(r.Context()))
		}
		perftrace.CataloguePhase(r.Context(), "handler")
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
		path = mediaBrowserCataloguePath(surface, path)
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

func mediaBrowserCataloguePath(surface, path string) string {
	path = strings.TrimPrefix(strings.ToLower(path), "/"+surface+"/")
	return strings.TrimPrefix(path, "/")
}
