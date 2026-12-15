package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/perftrace"
	"github.com/braedonsaunders/ether/internal/store"
	"golang.org/x/sync/semaphore"
)

// Only buffer finite catalogue responses. Playback, exports and event streams
// need to keep writing as data arrives and have their own deadlines.
func catalogueDeadline(surface string, next http.Handler, admission, sqliteBulkAdmission *semaphore.Weighted, sqliteReadGate *store.CatalogueReadGate) http.Handler {
	budget := 15 * time.Second
	if surface == "console" {
		// The preview may wait for the viewer's first personalization model.
		budget = 45 * time.Second
	}
	withDeadline := func(gate *semaphore.Weighted, listingOnly bool) http.Handler {
		run := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gate != nil {
				release := func() { gate.Release(1) }
				if listingOnly {
					release = sync.OnceFunc(release)
					r = r.WithContext(frontend.WithCatalogueListingRelease(r.Context(), release))
				}
				// Early returns and timed-out handlers still release on exit.
				defer release()
			}
			perftrace.CataloguePhase(r.Context(), "handler")
			next.ServeHTTP(w, r)
		})
		return http.TimeoutHandler(run, budget, http.StatusText(http.StatusGatewayTimeout))
	}
	regular := withDeadline(admission, false)
	bulk := withDeadline(sqliteBulkAdmission, true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !catalogueDeadlineRoute(surface, r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		handler, gate := regular, admission
		if sqliteReadGate != nil {
			ctx = sqliteReadGate.Context(ctx)
			if sqliteBulkAdmission != nil && surface == "jellyfin" && mediaBrowserCataloguePath(surface, r.URL.Path) == "items" {
				ctx = store.WithBulkCatalogueRead(ctx)
				handler, gate = bulk, sqliteBulkAdmission
			}
		}
		if surface != "console" {
			ctx = store.WithCatalogueRead(ctx)
		}
		if gate != nil {
			perftrace.CataloguePhase(ctx, "admission")
			wait, cancel := context.WithTimeout(ctx, budget)
			err := gate.Acquire(wait, 1)
			cancel()
			if err != nil {
				perftrace.CataloguePhase(ctx, "admission_timeout")
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
		}
		// Start the catalogue work budget after admission. The parent request
		// still bounds both stages if the client cancels or sets a deadline.
		ctx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		handler.ServeHTTP(w, r.WithContext(ctx))
		if outcome, ok := ctx.Value(catalogueOutcomeKey{}).(*catalogueOutcome); ok {
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				outcome.reason = "catalogue_deadline"
			case errors.Is(ctx.Err(), context.Canceled):
				outcome.reason = "request_canceled"
			}
		}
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
