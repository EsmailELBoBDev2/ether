package app

import (
	"context"
	"net/http"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/libraries"
	"github.com/braedonsaunders/ether/internal/localmedia"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
)

// Native local files (0.4): the localmedia service is built lazily over
// the app database, like other late-bound services, so unit tests that
// construct a partial App simply have no local files.

var localMediaMu sync.Mutex

func (a *App) localMediaService() *localmedia.Service {
	if a == nil || a.db == nil {
		return nil
	}
	localMediaMu.Lock()
	defer localMediaMu.Unlock()
	if a.localMedia != nil {
		return a.localMedia
	}
	svc, err := localmedia.New(a.db, localmedia.Options{Logger: a.log})
	if err != nil {
		if a.log != nil {
			a.log.Warn("local files unavailable", "err", err)
		}
		return nil
	}
	a.localMedia = svc
	return svc
}

// prepareLocalFile verifies the file still opens and returns the direct-file
// playback payload, the same ETHER-LOCAL shape Arr files use.
func (a *App) prepareLocalFile(ctx context.Context, release core.Release) ([]byte, error) {
	svc := a.localMediaService()
	if svc == nil {
		return nil, core.ErrNotAvailable
	}
	f, err := svc.OpenGUID(ctx, release.GUID)
	if err != nil {
		return nil, core.ErrSourceUnavailable
	}
	_ = f.Close()
	return (adapters.LocalPayload{LocalRef: release.GUID, ReleaseID: release.ID}).Encode(), nil
}

type localLibraryCreator struct{ libs *libraries.Service }

func (c localLibraryCreator) CreateLocalFolders(ctx context.Context, name string) (core.Library, error) {
	if c.libs == nil {
		return core.Library{}, core.ErrNotAvailable
	}
	return c.libs.CreateLocalFolders(ctx, name, core.Presentations{})
}

// localFoldersHandler is the owner API extension for Local folders,
// wired to the scan and match Runner.
func (a *App) localFoldersHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc := a.localMediaService()
		if svc == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"Local folders are not available"}`))
			return
		}
		deps := localmedia.HandlerDeps{
			Service:   svc,
			Libraries: localLibraryCreator{libs: a.libraries},
		}
		if runner := a.localRunner(); runner != nil {
			deps.Scanner = runner
			deps.Identifier = runner
		}
		localmedia.Handler(deps).ServeHTTP(w, r)
	})
}
