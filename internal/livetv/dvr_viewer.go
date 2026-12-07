package livetv

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

// Recording from a viewer's own apps. Every call is scoped to the signed-in
// viewer: they see and change only the jobs and rules they made. Jobs run
// as that viewer, so their channel access, parental rules and stream limit
// apply to the recording too (see dvrUser).

var (
	// ErrDVRNotAllowed means the viewer may not schedule recordings: the
	// owner has not turned on "Can record" for them, or Live TV is off
	// for them.
	ErrDVRNotAllowed = errors.New("this viewer may not record Live TV")
	// ErrDVROff means the server has no recorder.
	ErrDVROff = errDVROff
	// ErrDVRRecordingElsewhere means the recording runs on another server
	// in the cluster and cannot be stopped from this one.
	ErrDVRRecordingElsewhere = errors.New("this recording is running on another server")
)

// dvrViewerWindow bounds a viewer's recordings read: the guide never asks
// for more than a week.
const dvrViewerWindow = 7 * 24 * time.Hour

// DVRRecordAccess reports whether u may record from their apps, and why not.
// The owner always may; another viewer needs the owner's per-viewer switch.
// Delegated (short-lived) credentials never may.
func (s *Service) DVRRecordAccess(ctx context.Context, u *core.User) error {
	if s == nil || s.recorder == nil {
		return ErrDVROff
	}
	if u == nil || u.ID <= 0 || u.Delegated {
		return ErrDVRNotAllowed
	}
	if u.IsOwner {
		return nil
	}
	p, err := s.Policy(ctx, u.ID)
	if err != nil {
		return err
	}
	if p.Disabled || !p.Record {
		return ErrDVRNotAllowed
	}
	return nil
}

// DVRViewerJobs lists u's own jobs that overlap [from, until), leaving out
// airings that were cancelled or skipped.
func (s *Service) DVRViewerJobs(ctx context.Context, u *core.User, from, until time.Time) ([]dvr.Job, error) {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return nil, err
	}
	if !until.After(from) || until.Sub(from) > dvrViewerWindow {
		return nil, fmt.Errorf("the window must be positive and at most 7 days")
	}
	jobs, err := s.recorder.store.Jobs(ctx, dvr.JobQuery{
		UserID: u.ID, From: from, Until: until, Limit: 2000,
		Statuses: []dvr.JobStatus{dvr.JobScheduled, dvr.JobConflict, dvr.JobRecording, dvr.JobCompleted, dvr.JobPartial, dvr.JobFailed},
	})
	return jobs, err
}

// DVRViewerRules lists u's own recording rules.
func (s *Service) DVRViewerRules(ctx context.Context, u *core.User) ([]dvr.Rule, error) {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return nil, err
	}
	return s.recorder.store.Rules(ctx, u.ID)
}

// DVRRecordProgramme schedules one guide airing for u.
func (s *Service) DVRRecordProgramme(ctx context.Context, u *core.User, programmeID string) (dvr.Job, error) {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return dvr.Job{}, err
	}
	j, err := s.dvrScheduleOnce(ctx, u, dvrJobRequest{ProgrammeID: programmeID})
	if err == nil {
		s.recorder.Wake()
	}
	return j, err
}

// DVRRecordSeries makes a rule that records every airing of the show
// programmeID belongs to, on any channel u can watch, with the server's
// default padding and retention. A matching rule u already has is returned
// instead of a second one.
func (s *Service) DVRRecordSeries(ctx context.Context, u *core.User, programmeID string) (dvr.Rule, error) {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return dvr.Rule{}, err
	}
	p, err := s.dvrFindProgramme(ctx, u, programmeID)
	if err != nil {
		return dvr.Rule{}, err
	}
	if p.IsMovie() {
		return dvr.Rule{}, fmt.Errorf("a film has no series to record")
	}
	d := s.recorder
	rules, err := d.store.Rules(ctx, u.ID)
	if err != nil {
		return dvr.Rule{}, err
	}
	title := p.Show()
	for _, r := range rules {
		if r.Kind != dvr.RuleSeries || !r.Enabled || r.ChannelID != "" || r.Weekdays != 0 || r.SlotMinute >= 0 || r.NewOnly {
			continue
		}
		if p.ShowGUID != "" && r.ShowGUID != "" {
			if p.ShowGUID == r.ShowGUID {
				return r, nil
			}
			continue
		}
		if dvr.NormTitle(r.Title) == dvr.NormTitle(title) {
			return r, nil
		}
	}
	set := d.settings()
	rule := dvr.Rule{
		UserID: u.ID, Kind: dvr.RuleSeries, Title: title, ShowGUID: p.ShowGUID,
		SlotMinute: -1, Enabled: true, PrePad: set.PrePad, PostPad: set.PostPad,
		ProgrammeID: p.ID, Image: p.Thumb,
	}
	if err := d.store.SaveRule(ctx, &rule); err != nil {
		return dvr.Rule{}, err
	}
	d.Replan()
	return rule, nil
}

// DVRCancelJob cancels one of u's airings, or stops it and keeps what was
// recorded when it is running. Another viewer's job is not found.
func (s *Service) DVRCancelJob(ctx context.Context, u *core.User, id string) (dvr.Job, error) {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return dvr.Job{}, err
	}
	d := s.recorder
	j, err := d.store.Job(ctx, id)
	if err != nil {
		return dvr.Job{}, err
	}
	if j.UserID != u.ID {
		return dvr.Job{}, core.ErrNotFound
	}
	j, err = d.store.CancelJob(ctx, id)
	if errors.Is(err, dvr.ErrRunning) {
		if d.stop(id) {
			return j, nil
		}
		return j, ErrDVRRecordingElsewhere
	}
	return j, err
}

// DVRDeleteRule removes one of u's rules and its airings that have not
// started. Finished recordings stay. Another viewer's rule is not found.
func (s *Service) DVRDeleteRule(ctx context.Context, u *core.User, id string) error {
	if err := s.DVRRecordAccess(ctx, u); err != nil {
		return err
	}
	d := s.recorder
	r, err := d.store.Rule(ctx, id)
	if err != nil {
		return err
	}
	if r.UserID != u.ID {
		return core.ErrNotFound
	}
	if err := d.store.DeleteRule(ctx, id); err != nil {
		return err
	}
	d.Replan()
	return nil
}
