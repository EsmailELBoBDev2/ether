package livetv

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

func (s *Service) RecorderTag() string {
	if s.recorder == nil {
		return ""
	}
	return ViewerRoute("recorder", s.recorder.holder)
}

func (s *Service) WakeRecorder() {
	if s.recorder != nil {
		s.recorder.Wake()
	}
}

// One short preference window per newly due job. A wake does not extend
// it, and a resumed recording never waits for placement.
func (d *dvrRuntime) giveRecorderTime(ctx context.Context, job dvr.Job, now time.Time) time.Duration {
	start, _ := job.Window()
	if d.s.o.DeferRecording == nil || !job.Status.Pending() || !now.Before(start) {
		return 0
	}
	if until, ok := d.deferred[job.ID]; ok {
		return min(until.Sub(now), start.Sub(now))
	}
	if !d.s.o.DeferRecording(ctx, job.Programme.ChannelID) {
		return 0
	}
	if d.deferred == nil {
		d.deferred = map[string]time.Time{}
	}
	wait := min(2*time.Second, start.Sub(now))
	d.deferred[job.ID] = now.Add(wait)
	return wait
}

// RecordingRoute looks up the claim itself. A heartbeat cannot tell a
// viewer who won a lease in the same second. Until then a due recording
// gets first use of a sole line, without naming any prospective worker.
func (s *Service) RecordingRoute(ctx context.Context, id string) (owner string, reserved bool) {
	if s.recorder == nil {
		return "", false
	}
	rows, err := s.recorder.store.StartingChannels(ctx, s.o.Now().Add(dvrStartEarly))
	if err != nil || len(rows) == 0 {
		return "", false
	}
	account := s.SingleLineHint(ctx, id)
	for _, row := range rows {
		if row.Channel == id && row.Holder != "" {
			return ViewerRoute("recorder", row.Holder), account != ""
		}
		if account != "" && (row.Channel == id || s.SingleLineHint(ctx, row.Channel) == account) {
			reserved = true
		}
	}
	return "", reserved
}

// A viewer can join the recording only after its input is established.
func (s *Service) RecordingReady(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if ss.recorder != nil && ss.info.Channel.ID == id && ss.recorder.session.Load() != nil {
			return true
		}
	}
	return false
}
