package plex

import (
	"context"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

func (s *Server) projectSourceTrackRow(ctx context.Context, pr *Request, title *frontend.Title, media frontend.MediaInfo, release frontend.Release, ps *frontend.PlaySession, sel selection, manualSubtitle bool) (frontend.MediaInfo, selection) {
	if pr == nil || pr.User == nil || s.svc().subtitles == nil || media.Estimated || media.ExternalProbe || media.StreamListIncomplete {
		return media, sel
	}
	var revision string
	var opened time.Time
	if ps != nil {
		revision = frontend.PlaybackSourceRevision(ps)
		opened = ps.StartedAt
	} else if source, ok := s.playback().(frontend.WarmSourceTrackReader); ok {
		if warm, when, found := source.WarmSourceTrackFacts(ctx, pr.User, s.clientCapsForKey(pr, title.Key), title.Key); found {
			if release.ID == warm.ID || release.ID == "" || strings.HasPrefix(release.ID, frontend.VersionSelectorPrefix) {
				if release.ID == "" || strings.HasPrefix(release.ID, frontend.VersionSelectorPrefix) {
					release = warm
				}
				opened = when
			}
		}
	}
	var requested time.Time
	if pr.versionFlowKey == title.Key {
		requested = pr.sourceTrackRequestAt
	}
	// An existing complete probe needs no added allowance after opening.
	if opened.IsZero() {
		opened = requested
	}
	return s.projectPreparedPlexTracks(ctx, pr, title, media, release, revision, requested, opened, sel, manualSubtitle, pr.sourceTrackSubtitles)
}

func (s *Server) projectPreparedPlexTracks(ctx context.Context, pr *Request, title *frontend.Title, media frontend.MediaInfo, release frontend.Release, revision string, requested, opened time.Time, sel selection, manual bool, subtitles string) (frontend.MediaInfo, selection) {
	access := s.plexStreamAccess(pr.User)
	access.Device.ID, access.Item = pr.ClientID, title.Key
	// The provider track remains an external text file. Only dialects with
	// known sidecar support may receive an automatic selection.
	selectSidecar := subtitles != "burn" && (subtitles == "sidecar" || browserClient(pr) || plexMobileOrTVBedrockClient(pr) || plexFireTV(pr))
	info := frontend.ProjectSourceTracks(ctx, s.svc().subtitles, frontend.SourceTrackRequest{
		Access: access, Title: title, Media: media, ReleaseID: release.ID, ReleaseName: release.Name, SourceRevision: revision,
		RequestedAt: requested, SourceOpenedAt: opened, ManualSubtitle: manual, SuppressAutomaticSelection: !selectSidecar,
	})
	if !manual && selectSidecar {
		for pos := len(media.Streams); pos < len(info.Streams); pos++ {
			track := &info.Streams[pos]
			if track.Default && frontend.IsPreparedSourceTrack(track.ExternalURL) {
				for i := range info.Streams {
					if info.Streams[i].Type == "subtitle" {
						info.Streams[i].Default = i == pos
					}
				}
				sel.subtitle, sel.subtitleSet, sel.subtitleStream = pos, true, track
				break
			}
		}
	}
	return info, sel
}
