package livetv

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func TestDVRViewerAccessFollowsTheOwnersSwitch(t *testing.T) {
	owner := &core.User{ID: 1, IsOwner: true}
	s := testService(t, Options{
		DVR:       func() DVRSettings { return DVRSettings{Dir: t.TempDir()} },
		InputUser: func(context.Context) (*core.User, error) { return owner, nil },
	})
	ctx := t.Context()
	viewer := &core.User{ID: 2}
	if err := s.DVRRecordAccess(ctx, owner); err != nil {
		t.Fatalf("owner: %v", err)
	}
	if err := s.DVRRecordAccess(ctx, viewer); !errors.Is(err, ErrDVRNotAllowed) {
		t.Fatalf("viewer without the switch: %v", err)
	}
	if err := s.SavePolicy(ctx, Policy{UserID: viewer.ID, Record: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.DVRRecordAccess(ctx, viewer); err != nil {
		t.Fatalf("viewer with the switch: %v", err)
	}
	if err := s.DVRRecordAccess(ctx, &core.User{ID: 2, Delegated: true}); !errors.Is(err, ErrDVRNotAllowed) {
		t.Fatalf("delegated credential: %v", err)
	}
	if err := s.SavePolicy(ctx, Policy{UserID: viewer.ID, Record: true, Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.DVRRecordAccess(ctx, viewer); !errors.Is(err, ErrDVRNotAllowed) {
		t.Fatalf("viewer with Live TV off: %v", err)
	}

	off := testService(t, Options{InputUser: func(context.Context) (*core.User, error) { return owner, nil }})
	if err := off.DVRRecordAccess(ctx, owner); !errors.Is(err, ErrDVROff) {
		t.Fatalf("no recorder: %v", err)
	}
}

func TestDVRViewerSeesAndChangesOnlyTheirOwn(t *testing.T) {
	owner := &core.User{ID: 1, IsOwner: true}
	s := testService(t, Options{
		DVR:       func() DVRSettings { return DVRSettings{Dir: t.TempDir()} },
		InputUser: func(context.Context) (*core.User, error) { return owner, nil },
	})
	ctx := t.Context()
	alice, bob := &core.User{ID: 2}, &core.User{ID: 3}
	for _, u := range []*core.User{alice, bob} {
		if err := s.SavePolicy(ctx, Policy{UserID: u.ID, Record: true}); err != nil {
			t.Fatal(err)
		}
	}
	start := s.o.Now().Add(time.Hour)
	p := dvr.Programme{ID: "news-1", ChannelID: "news", Title: "News", Start: start, End: start.Add(time.Hour)}
	job, err := s.recorder.store.ScheduleOnce(ctx, alice.ID, p, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	rule := dvr.Rule{UserID: alice.ID, Kind: dvr.RuleSeries, Title: "News", SlotMinute: -1, Enabled: true}
	if err := s.recorder.store.SaveRule(ctx, &rule); err != nil {
		t.Fatal(err)
	}

	jobs, err := s.DVRViewerJobs(ctx, bob, start.Add(-time.Hour), start.Add(3*time.Hour))
	if err != nil || len(jobs) != 0 {
		t.Fatalf("bob sees %v, %v", jobs, err)
	}
	if rules, err := s.DVRViewerRules(ctx, bob); err != nil || len(rules) != 0 {
		t.Fatalf("bob sees rules %v, %v", rules, err)
	}
	if _, err := s.DVRCancelJob(ctx, bob, job.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("bob cancelled alice's recording: %v", err)
	}
	if err := s.DVRDeleteRule(ctx, bob, rule.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("bob deleted alice's rule: %v", err)
	}

	jobs, err = s.DVRViewerJobs(ctx, alice, start.Add(-time.Hour), start.Add(3*time.Hour))
	if err != nil || len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("alice sees %v, %v", jobs, err)
	}
	if _, err := s.DVRViewerJobs(ctx, alice, start, start.Add(8*24*time.Hour)); err == nil {
		t.Fatal("an eight-day window was read")
	}
	cancelled, err := s.DVRCancelJob(ctx, alice, job.ID)
	if err != nil || cancelled.Status != dvr.JobCancelled {
		t.Fatalf("alice cancelled: %v, %v", cancelled.Status, err)
	}
	if jobs, _ := s.DVRViewerJobs(ctx, alice, start.Add(-time.Hour), start.Add(3*time.Hour)); len(jobs) != 0 {
		t.Fatalf("a cancelled airing is still listed: %v", jobs)
	}
	if err := s.DVRDeleteRule(ctx, alice, rule.ID); err != nil {
		t.Fatalf("alice deleted her rule: %v", err)
	}
}
