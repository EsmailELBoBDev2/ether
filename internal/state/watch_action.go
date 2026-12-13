package state

import (
	"context"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type watchActionKind string

const (
	watchProgress   watchActionKind = "progress"
	watchScrobble   watchActionKind = "scrobble"
	watchUnscrobble watchActionKind = "unscrobble"
)

// progressWrite is one watch action. before links to the earlier actions
// that must survive when the queue coalesces positions for this item.
type progressWrite struct {
	kind             watchActionKind
	offset, duration time.Duration
	state            string
	timelineState    string
	at               time.Time
	before           *progressWrite
	origin           Origin
	skipResume       bool
	discAuthored     bool
	offline          *frontend.OfflineProgress
	offlineResult    *frontend.TimelinePersistenceResult
}

func (w progressWrite) keepsEarlyResume(offset, duration, resumeAfter time.Duration) bool {
	return w.discAuthored && (offset == 0 || notStartedWith(offset, duration, resumeAfter))
}

func (w progressWrite) explicit() bool {
	return strings.HasPrefix(w.state, "explicit-")
}

func (w progressWrite) completes() bool {
	if w.explicit() {
		return w.state == "explicit-complete"
	}
	return w.state != "progress" && ReachedWatchedThreshold(w.offset, w.duration)
}

func mergeProgress(old, w progressWrite) progressWrite {
	switch {
	case w.kind == watchScrobble || w.kind == watchUnscrobble:
		w.before = &old
	case old.explicit():
		w.before = old.before
		if old.completes() || old.state == "explicit-offline-clear" {
			w.before = &old
		}
	case !w.completes():
		w.before = old.before
		if old.completes() {
			w.before = &old
		}
	default:
		// A newer legacy completion replaces the previous legacy completion
		// for this viewing. Keep any older explicit actions.
		w.before = old.before
		if w.before != nil && !w.before.explicit() {
			w.before = w.before.before
		}
	}
	return w
}

// SQLite keeps the terminal head when a late legacy position arrives.
// Explicit actions already carry a decision made by the playback policy.
func mergePendingWatch(old, w progressWrite) (progressWrite, bool) {
	if w.kind == watchProgress {
		if old.kind != watchProgress ||
			(!old.explicit() || !w.explicit()) && old.completes() && !w.completes() ||
			old.state == "stopped" && w.state != "stopped" && !w.completes() {
			return w, false
		}
		if old.explicit() || w.explicit() {
			w = mergeProgress(old, w)
		} else {
			w.before = old.before
		}
	} else {
		w = mergeProgress(old, w)
	}
	if !w.at.After(old.at) {
		// Distinguish actions received in the same clock tick for replay.
		w.at = old.at.Add(time.Nanosecond)
	}
	return w, true
}

// watchActions returns the uncommitted suffix, newest first. Callers walk it
// backwards so each action sees the row left by its predecessor.
func watchActions(w *progressWrite, after time.Time) []*progressWrite {
	var actions []*progressWrite
	for ; w != nil && (after.IsZero() || w.at.After(after)); w = w.before {
		actions = append(actions, w)
	}
	return actions
}

func overlayPending(ws core.WatchStatus, w pendingWrite, counted bool, watchAt time.Time, resumeAfter time.Duration) core.WatchStatus {
	cur := row{ws: ws, counted: counted, watchAt: watchAt}
	w.progress.kind = w.kind
	actions := watchActions(&w.progress, watchAt)
	for i := len(actions) - 1; i >= 0; i-- {
		action := actions[i]
		reduceWatchAction(&cur, *action, action.at, resumeAfter)
	}
	return cur.ws
}

type watchEffect struct {
	applied   bool
	completed bool
	started   bool
	offset    time.Duration
	fraction  float64
}

// reduceWatchAction changes the watch row only. Persistence owns history,
// receipts, and events.
func reduceWatchAction(cur *row, w progressWrite, now time.Time, resumeAfter time.Duration) watchEffect {
	switch w.kind {
	case watchScrobble:
		cur.ws.ViewCount++
		cur.ws.ViewOffset = 0
		cur.counted = true
		cur.ws.LastViewedAt = now
	case watchUnscrobble:
		cur.ws.ViewCount = 0
		cur.ws.ViewOffset = 0
		cur.ws.Reading = nil
		cur.counted = false
	default:
		if !w.explicit() && w.state != "progress" {
			return reduceTimelineAction(cur, w, now, resumeAfter)
		}
		if w.state == "progress" {
			if !core.ResumeEligible(w.offset, 0, resumeAfter, true) {
				return watchEffect{}
			}
			cur.ws.ViewOffset = resumeOffset(w)
			cur.ws.LastViewedAt = now
		} else {
			if w.duration > 0 {
				cur.ws.Duration = w.duration
			}
			switch w.state {
			case "explicit-resume":
				cur.ws.ViewOffset = resumeOffset(w)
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
		}
	}
	cur.ws.UpdatedAt = now
	cur.watchAt = now
	return watchEffect{applied: true, completed: w.state == "explicit-complete", offset: w.offset}
}

func resumeOffset(w progressWrite) time.Duration {
	if w.skipResume {
		return 0
	}
	return w.offset
}

func reduceTimelineAction(cur *row, w progressWrite, now time.Time, resumeAfter time.Duration) watchEffect {
	if w.duration > 0 {
		cur.ws.Duration = w.duration
	}
	offset := w.offset
	if cur.ws.Duration > 0 && offset > cur.ws.Duration {
		offset = cur.ws.Duration
	}
	frac := 0.0
	if cur.ws.Duration > 0 {
		frac = float64(offset) / float64(cur.ws.Duration)
	}
	completed, started := false, false
	switch {
	case (w.offline != nil && w.offline.Played) || ReachedWatchedThreshold(offset, cur.ws.Duration):
		if (w.offline != nil && cur.ws.ViewCount == 0) || (w.offline == nil && !cur.counted) {
			cur.ws.ViewCount++
			completed = true
		}
		cur.counted = true
		cur.ws.ViewOffset = 0
	case w.offline != nil && cur.ws.ViewCount > 0:
		// A delayed partial viewing cannot undo a completed viewing.
	case !w.skipResume && w.keepsEarlyResume(offset, cur.ws.Duration, resumeAfter):
		// Disc navigation can move the playhead into an early chapter
		// without the viewer choosing to restart their library playback.
	case notStartedWith(offset, cur.ws.Duration, resumeAfter):
		// Not really started (or rewound to the beginning): no resume
		// point. `counted` is left alone so scrubbing back and forth
		// over the end of one viewing cannot inflate the view count.
		cur.ws.ViewOffset = 0
	default:
		if w.skipResume {
			// Record playback recency (and allow completion at >=90%) but
			// never save a resume offset for non-resumable media (e.g. music tracks).
			cur.counted = false
			cur.ws.ViewOffset = 0
		} else {
			started = cur.ws.ViewOffset == 0 && !cur.counted && w.state != "stopped"
			cur.counted = false // a (re)viewing in progress
			cur.ws.ViewOffset = offset
		}
	}
	cur.ws.LastViewedAt = now
	if w.offline == nil || now.After(cur.ws.UpdatedAt) {
		cur.ws.UpdatedAt = now
	}
	cur.watchAt = now

	return watchEffect{applied: true, offset: offset, fraction: frac, completed: completed, started: started}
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
	actions := watchActions(&w, time.Time{})
	for i := len(actions) - 1; i >= 0; i-- {
		action := actions[i]
		actx := WithOrigin(ctx, action.origin)
		if pending || action.explicit() {
			actx = context.WithValue(actx, watchReplayKey{}, true)
		}
		var err error
		switch action.kind {
		case watchScrobble:
			err = s.scrobbleAt(actx, k.user, k.key, action.at)
		case watchUnscrobble:
			err = s.unscrobbleAt(actx, k.user, k.key, action.at)
		default:
			err = s.progressAt(actx, k.user, k.key, *action)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
