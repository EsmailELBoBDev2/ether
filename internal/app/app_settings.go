package app

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/braedonsaunders/ether/internal/appprefs"
)

// App settings (package appprefs): the playback and app choices Vela shows
// under Settings, kept per viewer on the server so they follow the viewer
// to every device. Vela reads and writes them over /vela/v0/app-settings,
// the owner from the viewer's console page, and the Jellyfin and Emby
// frontends read the ones their clients support.

// appSettingsRuntime is the App's app settings state.
type appSettingsRuntime struct {
	once sync.Once
	docs *appprefs.Store
	// mu keeps one change from overwriting another made at the same time.
	mu sync.Mutex
}

func (a *App) appSettingsStore() *appprefs.Store {
	a.appSettings.once.Do(func() { a.appSettings.docs = appprefs.New(a.db) })
	return a.appSettings.docs
}

// appSettingsHost is frontend.AppSettings, for the client frontends and
// the console.
type appSettingsHost struct{ a *App }

func (h appSettingsHost) AppSettings(ctx context.Context, viewerID int64) (appprefs.Reply, error) {
	doc, stored, err := h.a.appSettingsStore().Get(ctx, viewerID)
	if err != nil {
		return appprefs.Reply{}, err
	}
	return appprefs.Reply{Settings: doc, Stored: stored}, nil
}

func (h appSettingsHost) SaveAppSettings(ctx context.Context, viewerID int64, change json.RawMessage) (appprefs.Reply, error) {
	h.a.appSettings.mu.Lock()
	defer h.a.appSettings.mu.Unlock()
	docs := h.a.appSettingsStore()
	current, _, err := docs.Get(ctx, viewerID)
	if err != nil {
		return appprefs.Reply{}, err
	}
	next, err := appprefs.Patch(current, change)
	if err != nil {
		return appprefs.Reply{}, err
	}
	saved, err := docs.Put(ctx, viewerID, next)
	if err != nil {
		return appprefs.Reply{}, err
	}
	return appprefs.Reply{Settings: saved, Stored: true}, nil
}
