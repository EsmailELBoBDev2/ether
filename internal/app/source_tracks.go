package app

import (
	"cmp"
	"context"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/subtitles"
	"github.com/braedonsaunders/ether/internal/trackprefs"
)

var _ frontend.SourceTrackReader = subtitleSurface{}

func subtitleTrackScope(title *core.Title, device string) trackprefs.Scope {
	scope := trackprefs.Scope{Device: device}
	if title.ShowKey != 0 {
		scope.Series = strconv.FormatInt(int64(title.ShowKey), 10)
	} else if title.Key.Kind() == core.KindEpisode {
		scope.Series = strconv.FormatInt(int64(core.ShowKey(title.Key.TMDB())), 10)
	}
	if section, ok := brokerSectionFor(func(core.MediaType) (int, bool) { return 0, false })(title.Type); ok {
		scope.Library = strconv.Itoa(section)
	}
	return scope
}

func (s subtitleSurface) ProjectSourceTracks(ctx context.Context, request frontend.SourceTrackRequest) core.MediaInfo {
	info := request.Media
	if s.app == nil || s.app.subtitles == nil || request.Access.Viewer == nil || request.Title == nil ||
		request.Access.Device.ID == "" || info.Estimated || info.ExternalProbe || info.StreamListIncomplete || info.Video() == nil ||
		request.ReleaseName == "" || (request.ReleaseID == "" && request.SourceRevision == "") || ctx.Err() != nil {
		return info
	}
	user, title := request.Access.Viewer, request.Title
	src := subtitles.PreparedTrackSource{ReleaseID: request.ReleaseID, Revision: request.SourceRevision, Size: cmp.Or(info.FileSize, info.Size)}
	rel := core.Release{ID: request.ReleaseID, Name: request.ReleaseName}
	info.Streams = append(core.CloneMediaInfo(info).Streams, s.CachedReleaseSidecars(ctx, title, user, info, rel)...)
	if s.app.trackprefs == nil || s.app.cfg == nil || request.ManualSubtitle || !s.app.subtitles.Enabled() {
		return info
	}
	rules, understood, remembered, err := s.app.trackprefs.AutomaticSubtitleRules(ctx, user.ID, title.Key, title.Language, subtitleTrackScope(title, request.Access.Device.ID))
	if err != nil {
		return info
	}
	p := subtitles.AutomaticPlayback{Title: title, Viewer: user.ID, Release: request.ReleaseName, Playing: true,
		Remembered: remembered, Languages: rules.SubtitleLanguages, UnderstoodAudio: understood,
		Preferences: subtitles.Preferences{Mode: rules.SubtitleMode, Style: rules.SubtitleStyle}, Streams: info.Streams}
	deadline := request.BackgroundUntil
	if !request.RequestedAt.IsZero() {
		p.AtStart = true
		deadline = frontend.StartupTrackDeadline(request.RequestedAt, request.SourceOpenedAt)
	}
	if request.Access.Protocol == "plex" {
		p.Streams = s.app.subtitles.WithoutMaterializedPreparedTracks(p, src)
	}
	tracks := s.app.subtitles.PrepareTracks(ctx, s.app.background.Start, subtitles.NewAutomaticBudget(s.app.db), p, src, deadline)
	if len(tracks) != 0 && !request.SuppressAutomaticSelection && s.app.cfg.Read().OpenSubtitles.AutomaticPreferred {
		tracks[0].Default = true
	}
	if request.Access.Protocol == "plex" {
		if len(tracks) > 0 {
			info.Streams = p.Streams
		}
		for i := range tracks {
			tracks[i].ExternalURL = core.PreparedSubtitleWireKey(tracks[i].ExternalURL)
		}
	}
	info.Streams = append(info.Streams, core.MergeSidecars(info.Streams, tracks)...)
	return info
}

func (a *App) prepareDetailTracks(title *core.Title, user *core.User, caps core.ClientCaps, rel core.Release, info core.MediaInfo) {
	if a.subtitles == nil || !a.subtitles.Enabled() || title == nil || user == nil || caps.ClientID == "" {
		return
	}
	a.background.Start(func(ctx context.Context) {
		surface := subtitleSurface{app: a, surface: string(caps.Protocol)}
		protocol := frontend.Protocol(caps.Protocol)
		device := caps.ClientID
		if protocol != "plex" {
			device = strings.TrimPrefix(device, frontend.PlaybackClientID(protocol, ""))
		}
		media := surface.ProjectSourceTracks(ctx, frontend.SourceTrackRequest{
			Access: frontend.SessionAccess{Viewer: user, Device: frontend.Device{ID: device}, Protocol: protocol},
			Title:  title, Media: info, ReleaseID: rel.ID, ReleaseName: rel.Name, BackgroundUntil: time.Now().Add(15 * time.Second),
		})
		for _, track := range media.Streams[len(info.Streams):] {
			if frontend.IsPreparedSourceTrack(track.ExternalURL) {
				a.notifySourceTracks(ctx, title, user.ID)
				break
			}
		}
	})
}

func (a *App) notifySourceTracks(ctx context.Context, title *core.Title, viewer int64) {
	if ctx.Err() != nil || a.frontends == nil || a.frontends.registry == nil {
		return
	}
	if inst, ok := a.frontends.registry.Instance("plex"); ok {
		if observer, ok := inst.(frontend.DetailMediaObserver); ok {
			observer.NotifyDetailMedia(title.Key, title.Type, title.Title, viewer)
		}
	}
	if a.sessionEvents != nil {
		_ = a.sessionEvents.Publish(ctx, frontend.Event{Type: "LibraryChanged", Cause: frontend.EventCauseItemUpdated, ViewerID: viewer, Item: title.Key})
	}
}

func (a *App) openPreparedSubtitle(ctx context.Context, ps *core.PlaySession, id, format string) (io.ReadCloser, string, error) {
	if ps == nil || ps.PreparedOnly || a.playback == nil || a.subtitles == nil {
		return nil, "", core.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	revision := core.SourceRevision(ps)
	lease, err := a.playback.LeaseStartingSubtitleSource(ctx, ps.ID, revision)
	if err != nil && ps.ViewerState == "paused" {
		lease, err = a.playback.LeaseManualSubtitleSource(ctx, ps.ID, revision)
	}
	if err != nil {
		return nil, "", err
	}
	defer lease.Close()
	defer context.AfterFunc(lease.Context, cancel)()
	src := subtitles.PreparedTrackSource{Revision: revision, ReleaseID: lease.Session.Source.ReleaseID(), Size: lease.Session.Source.Size()}
	start := func(fetch func(context.Context)) bool {
		return a.background.Start(func(parent context.Context) {
			sourceCtx, stop := context.WithCancel(parent)
			defer stop()
			defer context.AfterFunc(lease.Context, stop)()
			if lease.Context.Err() != nil {
				stop()
			}
			fetch(sourceCtx)
		})
	}
	return a.subtitles.OpenPreparedTrack(ctx, start, subtitles.NewAutomaticBudget(a.db), ps.UserID, ps.Key, ps.ID, src, id, format)
}

func (s subtitleSurface) OpenPreparedSubtitle(ctx context.Context, access frontend.SessionAccess, playID, id, format string) (io.ReadCloser, string, error) {
	if access.Viewer == nil || access.Device.ID == "" || access.Item == 0 || s.app.playback == nil {
		return nil, "", core.ErrNotFound
	}
	ps, ok := s.app.playback.Session(playID)
	if !ok || ps == nil || ps.UserID != access.Viewer.ID || ps.ClientID != access.Device.ID || ps.Key != access.Item {
		return nil, "", core.ErrNotFound
	}
	return s.app.openPreparedSubtitle(ctx, ps, id, format)
}
