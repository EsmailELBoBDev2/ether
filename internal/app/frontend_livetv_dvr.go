package app

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/livetv"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

var _ frontend.LiveRecorder = surfaceLiveTV{}

// recorder resolves the signed-in viewer for a recording call. A delegated
// credential keeps its flag, so it can never record.
func (s surfaceLiveTV) recorder(ctx context.Context, v *core.Viewer) (*core.User, error) {
	u, err := s.viewer(ctx, v)
	if err != nil {
		return nil, err
	}
	copy := *u
	u = &copy
	u.Delegated = u.Delegated || v.Delegated
	if err := liveRecordError(s.app.livetv.DVRRecordAccess(ctx, u)); err != nil {
		return nil, err
	}
	return u, nil
}

func (s surfaceLiveTV) LiveRecordAccess(ctx context.Context, v *core.Viewer) error {
	_, err := s.recorder(ctx, v)
	return err
}

func (s surfaceLiveTV) LiveRecordings(ctx context.Context, v *core.Viewer, from, until time.Time) ([]frontend.LiveRecording, []frontend.LiveRecordingRule, error) {
	u, err := s.recorder(ctx, v)
	if err != nil {
		return nil, nil, err
	}
	jobs, err := s.app.livetv.DVRViewerJobs(ctx, u, from, until)
	if err != nil {
		return nil, nil, liveRecordError(err)
	}
	rules, err := s.app.livetv.DVRViewerRules(ctx, u)
	if err != nil {
		return nil, nil, liveRecordError(err)
	}
	out := make([]frontend.LiveRecording, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, liveRecording(j))
	}
	outRules := make([]frontend.LiveRecordingRule, 0, len(rules))
	for _, r := range rules {
		outRules = append(outRules, liveRecordingRule(r))
	}
	return out, outRules, nil
}

func (s surfaceLiveTV) RecordLiveProgramme(ctx context.Context, v *core.Viewer, programmeID string) (frontend.LiveRecording, error) {
	u, err := s.recorder(ctx, v)
	if err != nil {
		return frontend.LiveRecording{}, err
	}
	j, err := s.app.livetv.DVRRecordProgramme(s.withApp(ctx), u, programmeID)
	if err != nil {
		return frontend.LiveRecording{}, liveRecordError(err)
	}
	return liveRecording(j), nil
}

func (s surfaceLiveTV) RecordLiveSeries(ctx context.Context, v *core.Viewer, programmeID string) (frontend.LiveRecordingRule, error) {
	u, err := s.recorder(ctx, v)
	if err != nil {
		return frontend.LiveRecordingRule{}, err
	}
	r, err := s.app.livetv.DVRRecordSeries(s.withApp(ctx), u, programmeID)
	if err != nil {
		return frontend.LiveRecordingRule{}, liveRecordError(err)
	}
	return liveRecordingRule(r), nil
}

func (s surfaceLiveTV) CancelLiveRecording(ctx context.Context, v *core.Viewer, id string) error {
	u, err := s.recorder(ctx, v)
	if err != nil {
		return err
	}
	_, err = s.app.livetv.DVRCancelJob(ctx, u, id)
	return liveRecordError(err)
}

func (s surfaceLiveTV) DeleteLiveRecordingRule(ctx context.Context, v *core.Viewer, id string) error {
	u, err := s.recorder(ctx, v)
	if err != nil {
		return err
	}
	return liveRecordError(s.app.livetv.DVRDeleteRule(ctx, u, id))
}

func liveRecordError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, livetv.ErrDVROff):
		return frontend.ErrLiveRecordingOff
	case errors.Is(err, livetv.ErrDVRNotAllowed):
		return frontend.ErrLiveRecordingNotAllowed
	case errors.Is(err, livetv.ErrDVRRecordingElsewhere):
		return frontend.ErrLiveRecordingElsewhere
	}
	return err
}

func liveRecording(j dvr.Job) frontend.LiveRecording {
	return frontend.LiveRecording{
		ID: j.ID, ProgrammeID: j.Programme.ID, ChannelID: j.Programme.ChannelID, Title: j.Programme.Title,
		Start: j.Programme.Start, End: j.Programme.End, Status: string(j.Status), RuleID: j.RuleID,
	}
}

func liveRecordingRule(r dvr.Rule) frontend.LiveRecordingRule {
	return frontend.LiveRecordingRule{ID: r.ID, Title: r.Title, ChannelID: r.ChannelID, ProgrammeID: r.ProgrammeID}
}
