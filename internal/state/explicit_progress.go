package state

import (
	"context"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

func (s *State) explicitProgressAt(ctx context.Context, user int64, key core.RatingKey, w progressWrite) error {
	skipResume := w.skipResume || s.shouldSkipResume(ctx, key)
	return s.updateAt(ctx, user, []core.RatingKey{key}, w.at, func(cur *row, now time.Time) (bool, bool, []Event) {
		if !w.at.IsZero() && watchWriteStale(ctx, now, cur.watchAt) {
			cur.skipSave = true
			return false, false, nil
		}
		complete := w.state == "explicit-complete"
		before := cur.ws.ViewOffset
		if w.duration > 0 {
			cur.ws.Duration = w.duration
		}
		switch w.state {
		case "explicit-resume":
			if skipResume {
				cur.ws.ViewOffset = 0
			} else {
				cur.ws.ViewOffset = w.offset
			}
			cur.ws.LastViewedAt = now
		case "explicit-complete":
			cur.ws.ViewOffset = 0
			cur.ws.ViewCount++
			cur.ws.LastViewedAt = now
		case "explicit-clear":
			cur.ws.ViewOffset = 0
		case "explicit-offline-clear":
			cur.ws.ViewOffset = 0
			cur.ws.ViewCount = 0
		}
		cur.ws.UpdatedAt = now
		cur.watchAt = now
		ev := Event{Kind: EventProgress, UserID: user, Key: key, Offset: w.offset, HasOffset: !w.origin.TimelinePositionOmitted, Duration: cur.ws.Duration, Completed: complete, State: w.timelineState, At: now}
		if complete {
			ev.Fraction = 1
			completion := ev
			completion.Kind = EventCompleted
			if ev.State != "" {
				// Close live playback while keeping the completed watch as
				// the sole event that describes the persisted change.
				ev.Kind = EventPlayback
				return key.Kind() != core.KindPlaylist, true, []Event{ev, completion}
			}
			return key.Kind() != core.KindPlaylist, true, []Event{completion}
		}
		if ev.Duration > 0 {
			ev.Fraction = min(float64(ev.Offset)/float64(ev.Duration), 1)
		}
		ev.ResumeSet, ev.Resume = !skipResume && cur.ws.ViewOffset != before, cur.ws.ViewOffset
		return false, false, []Event{ev}
	})
}

type watchReplayKey struct{}

func watchWriteStale(ctx context.Context, at, stored time.Time) bool {
	replay, _ := ctx.Value(watchReplayKey{}).(bool)
	return at.Before(stored) || (replay && at.Equal(stored))
}

// applyWatchChain writes each retained action oldest first. Check the durable
// watch timestamp inside the row update so retrying a partly applied chain, or
// extending its head during a flush, cannot count the same action twice.
func (s *State) applyWatchChain(ctx context.Context, k progressKey, w progressWrite, pending bool) error {
	var actions []progressWrite
	for action := &w; action != nil; action = action.before {
		actions = append(actions, *action)
	}
	for i := len(actions) - 1; i >= 0; i-- {
		action := actions[i]
		actx := WithOrigin(ctx, action.origin)
		if pending || strings.HasPrefix(action.state, "explicit-") {
			actx = context.WithValue(actx, watchReplayKey{}, true)
		}
		var err error
		switch action.kind {
		case watchScrobble:
			err = s.scrobbleAt(actx, k.user, k.key, action.at)
		case watchUnscrobble:
			err = s.unscrobbleAt(actx, k.user, k.key, action.at)
		default:
			err = s.progressAt(actx, k.user, k.key, action)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// ApplyWatchMutation persists a decision already made by the caller's policy.
func (s *State) ApplyWatchMutation(ctx context.Context, user int64, key core.RatingKey, m frontend.WatchMutation) error {
	switch m.Kind {
	case "resume", "complete", "clear", "offline-clear":
	default:
		return core.ErrNotAvailable
	}
	return s.Progress(frontend.WithTimelineStatus(ctx, m.ReportedState), user, key, m.Offset, m.Duration, "explicit-"+m.Kind)
}

// ObservePlayback publishes a live report without writing resume or history.
func (s *State) ObservePlayback(ctx context.Context, user int64, key core.RatingKey, offset, duration time.Duration, status string) {
	if duration <= 0 || (key.Kind() != core.KindMovie && key.Kind() != core.KindEpisode) {
		return
	}
	switch status {
	case "playing", "buffering", "paused", "stopped":
		offset = min(max(offset, 0), duration)
		origin := originFrom(ctx)
		s.emit(Event{Kind: EventPlayback, UserID: user, Key: key, Offset: offset, HasOffset: !origin.TimelinePositionOmitted, Duration: duration,
			Fraction: float64(offset) / float64(duration), State: status, At: s.now().UTC(), Origin: origin})
	}
}
