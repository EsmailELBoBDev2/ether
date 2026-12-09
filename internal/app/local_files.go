package app

import (
	"context"
	"net/http"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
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

// prepareLocalFile verifies the release is a granted local-file release whose
// ID matches its GUID, checks that the file still opens under the viewer's
// permissions, and returns the direct-file playback payload, the same
// ETHER-LOCAL shape Arr files use.
func (a *App) prepareLocalFile(ctx context.Context, release core.Release) ([]byte, error) {
	if !release.GrantedLocalFile() || release.ID != localmedia.ReleaseIDFor(release.GUID) {
		return nil, core.ErrNotAvailable
	}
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

type localLibraryCreator struct{ app *App }

func (c localLibraryCreator) CreateLocalFolders(ctx context.Context, name string) (core.Library, error) {
	if c.app == nil || c.app.libraries == nil {
		return core.Library{}, core.ErrNotAvailable
	}
	return c.app.libraries.CreateLocalFolders(ctx, name, core.Presentations{})
}

// localFoldersHandler is the owner API extension for Local folders. It
// returns localmedia.Handler (*http.ServeMux) directly so route identities
// are preserved without per-request mux allocation; the service and the
// scan/match Runner are resolved lazily per call.
func (a *App) localFoldersHandler() http.Handler {
	lazy := lazyLocalRunner{app: a}
	return localmedia.Handler(localmedia.HandlerDeps{
		ServiceFunc: a.localMediaService,
		Libraries:   localLibraryCreator{app: a},
		Scanner:     lazy,
		Identifier:  lazy,
	})
}

// lazyLocalRunner forwards to the app's Runner, created on first use, so
// the owner API can be mounted before Local folders are configured.
type lazyLocalRunner struct{ app *App }

func (l lazyLocalRunner) runner() (*localmedia.Runner, error) {
	if r := l.app.localRunner(); r != nil {
		return r, nil
	}
	return nil, core.ErrNotAvailable
}

func (l lazyLocalRunner) AddRoot(ref localmedia.RootRef) {
	if r, err := l.runner(); err == nil {
		r.AddRoot(ref)
	}
}

func (l lazyLocalRunner) Kick(rootID string) {
	if r, err := l.runner(); err == nil {
		r.Kick(rootID)
	}
}

func (l lazyLocalRunner) ScanRoot(ctx context.Context, rootID string) (localmedia.ScanSummary, error) {
	r, err := l.runner()
	if err != nil {
		return localmedia.ScanSummary{}, err
	}
	return r.ScanRoot(ctx, rootID)
}

func (l lazyLocalRunner) Rescan(ctx context.Context, rootID, dirRel string) (localmedia.ScanSummary, error) {
	r, err := l.runner()
	if err != nil {
		return localmedia.ScanSummary{}, err
	}
	return r.Rescan(ctx, rootID, dirRel)
}

func (l lazyLocalRunner) PollOnce(ctx context.Context, rootID string) (localmedia.ScanSummary, error) {
	r, err := l.runner()
	if err != nil {
		return localmedia.ScanSummary{}, err
	}
	return r.PollOnce(ctx, rootID)
}

func (l lazyLocalRunner) Propose(ctx context.Context, rootPath, relDir string, entries []localmedia.Entry) ([]localmedia.Proposal, error) {
	r, err := l.runner()
	if err != nil {
		return nil, err
	}
	return r.Propose(ctx, rootPath, relDir, entries)
}
