package app

import (
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/frontends/vela"
	"github.com/braedonsaunders/ether/internal/operatorpolicy"
	"github.com/braedonsaunders/ether/internal/transcode"
)

func (a *App) velaPreparedDownloads(playback core.Playback) *vela.PreparedDownloads {
	remuxer, ok := a.downloadRemuxer.(*transcode.DownloadRemuxer)
	if !ok || a.mediaFiles == nil || a.cache == nil {
		return nil
	}
	return &vela.PreparedDownloads{
		Pool: a.mediaFiles, PoolReady: func() bool {
			c := a.cfg.Read()
			return c.OperatorPolicy().Allows(operatorpolicy.PersistentCache) && c.EffectiveCache().Mode != "off" &&
				a.cache.CheckVolume() == nil && a.mediaFiles.Writable()
		},
		Node: a.cacheNodeID(), SharedPool: a.cache.Shared(),
		Encoder: remuxer, Playback: playback, KindSource: a.kindSourceFunc(),
		Failure: func(key core.RatingKey, viewer int64, id, code, name string) {
			if a.eventBus == nil {
				return
			}
			_ = a.eventBus.PublishTyped(events.EventPlaybackSessionFailed, events.PlaybackSessionFailedPayload{
				Stage: "download", TitleKey: key.String(), TitleName: name,
				ReasonCode: code, Reason: vela.PreparedDownloadMessage(code),
				Viewer: events.PlaybackViewerContext{ID: viewer},
				Client: events.PlaybackClientContext{Product: "Vela", Protocol: "vela"},
			}, events.WithCorrelation(events.Correlation{ViewerID: viewer, TitleID: key.String(), SessionID: id}))
		},
	}
}
