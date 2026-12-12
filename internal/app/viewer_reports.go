package app

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/problems"
	"github.com/braedonsaunders/ether/internal/resolver"
)

type viewerReports struct{ a *App }

func (v viewerReports) ReportablePlays(ctx context.Context, viewerID int64) ([]core.ReportablePlay, error) {
	plays, err := v.a.core.ReportablePlays(ctx, viewerID)
	if err != nil {
		return nil, err
	}
	for i := range plays {
		plays[i].Reported, err = v.a.problemsService().ViewerReportedRelease(ctx, viewerID, plays[i].ReleaseID)
		if err != nil {
			return nil, err
		}
	}
	return plays, nil
}

func (v viewerReports) ReportPlay(ctx context.Context, viewer *core.Viewer, playID, reason, note string) error {
	play, err := v.a.core.ReportablePlay(ctx, viewer.ID, playID)
	if err != nil {
		return err
	}
	name := cmp.Or(viewer.Title, viewer.Username)
	title := problems.TitleRef{Key: play.Key.String(), Title: play.Title}
	id, err := v.a.problemsService().ReportRelease(ctx, viewer.ID, problems.Ref{ID: strconv.FormatInt(viewer.ID, 10), Name: name},
		title, play.ReleaseID, play.ReleaseName, reason, note)
	if err != nil {
		return err
	}
	link := ""
	if base := strings.TrimRight(config.EnvPublicURL(), "/"); base != "" {
		link = base + "/ether/problems/open?problem=" + id
	}
	v.a.publishEvent(events.EventViewerReleaseReported, events.ViewerReleaseReportedPayload{
		ViewerID: viewer.ID, Username: name, TitleKey: title.Key, TitleName: title.Title,
		ReleaseID: play.ReleaseID, ReleaseName: play.ReleaseName, Reason: reason, Note: problems.Scrub(note), LinkURL: link,
	}, events.WithSource("viewer"))
	return nil
}

func (a *App) blockReportedRelease(ctx context.Context, problemID string) error {
	id, name, title, err := a.problemsService().ReportedRelease(ctx, problemID)
	if err != nil {
		return err
	}
	key, _ := core.ParseRatingKey(title.Key)
	_, err = a.blockBadRelease(ctx, resolver.BlockRequest{ReleaseID: id, Name: name, TitleKey: key, TitleName: title.Title},
		"Blocked after a viewer report")
	return err
}
