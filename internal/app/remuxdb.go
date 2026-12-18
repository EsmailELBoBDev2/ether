package app

import (
	"context"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/remuxdb"
)

// newRemuxDB starts the RemuxDB lookups behind version details. They stay
// idle until the owner turns remuxdb.enabled on.
func (a *App) newRemuxDB() func(context.Context, *core.User, *core.Title, core.SelectedReleaseFile) (core.MediaInfo, bool) {
	svc := remuxdb.New(remuxdb.Options{
		Config:   func() config.RemuxDB { return a.cfg.Read().RemuxDB },
		OnUpdate: a.notifyRemuxDBDetails,
	})
	a.closers = append(a.closers, svc.Close)
	return func(ctx context.Context, viewer *core.User, title *core.Title, file core.SelectedReleaseFile) (core.MediaInfo, bool) {
		if viewer == nil || !core.IsTitleTrackDetail(ctx, title.Key) || !a.cfg.Read().RemuxDB.Enabled {
			return core.MediaInfo{}, false
		}
		if remuxdb.TitleID(title) == "" && a.catalog != nil {
			copy := *title
			key := title.Key
			switch title.Type {
			case core.TypeMovie:
				if !key.IsPluginKey() && title.IDs.TMDB > 0 {
					key = core.MovieKey(title.IDs.TMDB)
				}
			case core.TypeEpisode:
				key = title.EpisodeShowKey()
				if !key.IsPluginKey() && title.ShowIDs.TMDB > 0 {
					key = core.ShowKey(title.ShowIDs.TMDB)
				}
			default:
				return core.MediaInfo{}, false
			}
			if key != 0 {
				if stored, err := a.catalog.CachedTitle(ctx, key); err == nil {
					if title.Type == core.TypeEpisode {
						copy.ShowIDs.IMDB = stored.IDs.IMDB
					} else {
						copy.IDs.IMDB = stored.IDs.IMDB
					}
				}
			}
			title = &copy
		}
		return svc.Lookup(title, file, viewer.ID)
	}
}

func (a *App) notifyRemuxDBDetails(ctx context.Context, updates []remuxdb.DetailUpdate) {
	for _, update := range updates {
		if a.frontends != nil && a.frontends.registry != nil {
			if inst, ok := a.frontends.registry.Instance("plex"); ok {
				if observer, ok := inst.(frontend.DetailMediaObserver); ok {
					observer.NotifyDetailMedia(update.Item, update.Kind, update.Title, update.ViewerID)
				}
			}
		}
		if a.sessionEvents != nil {
			err := a.sessionEvents.Publish(ctx, frontend.Event{
				Type: "LibraryChanged", Cause: frontend.EventCauseItemUpdated, ViewerID: update.ViewerID, Item: update.Item,
			})
			if err != nil && a.log != nil {
				a.log.Debug("RemuxDB detail notification failed", "err", err)
			}
		}
	}
}
