package stream

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/logredact"
)

type earlyNZBStatsKey struct{}

type earlyNZBStats struct {
	present sync.Map
}

func openingSTATPresent(ctx context.Context, id string) bool {
	early, _ := ctx.Value(earlyNZBStatsKey{}).(*earlyNZBStats)
	if early == nil {
		return false
	}
	_, ok := early.present.Load(id)
	return ok
}

// BeginNZBOpening gives one actual Play candidate a bounded connection and
// STAT head start. Only a positive answer for the exact message ID can count
// toward the normal sample. Missing and undecided IDs follow normal health
// checks, including alternate and repair handling.
func (e *Engine) BeginNZBOpening(ctx context.Context, releaseID string) (context.Context, func()) {
	warm, ok := e.fetcher.(interface{ WarmPlayConnection(context.Context) error })
	if !ok {
		return ctx, func() {}
	}
	type article struct {
		id       string
		postedAt time.Time
	}
	opening := make(chan article, 2)
	state := &earlyNZBStats{}
	work, cancel := context.WithTimeout(ctx, 4*time.Second)
	ref := logredact.Fingerprint(releaseID)
	started := time.Now()
	var workers sync.WaitGroup
	// One worker can already use a parsed ID while the other gets a
	// connection ready. The prefix parser supplies at most two IDs.
	for worker := range 2 {
		workers.Go(func() {
			if worker == 0 {
				err := warm.WarmPlayConnection(work)
				e.log.DebugContext(work, "cold Usenet connection warm", "release_ref", ref,
					"dial_ms", time.Since(started).Milliseconds(), "outcome", logredact.ErrorKind(err))
			}
			for {
				select {
				case a := <-opening:
					if work.Err() != nil {
						return
					}
					at := time.Now()
					present, err := e.fetcher.Stat(core.WithPostedAt(work, a.postedAt), a.id)
					if present && err == nil {
						state.present.Store(a.id, struct{}{})
					}
					e.log.DebugContext(work, "cold Usenet opening STAT", "release_ref", ref,
						"start_ms", at.Sub(started).Milliseconds(), "stat_ms", time.Since(at).Milliseconds(),
						"present", present, "outcome", logredact.ErrorKind(err))
				case <-work.Done():
					return
				}
			}
		})
	}
	ctx = context.WithValue(ctx, earlyNZBStatsKey{}, state)
	var offered atomic.Int32
	ctx = core.WithNZBSegmentObserver(ctx, func(id string, postedAt time.Time) {
		if offered.Add(1) > int32(cap(opening)) {
			return
		}
		select {
		case opening <- article{id, postedAt}:
		case <-work.Done():
		default:
		}
	})
	return ctx, func() {
		cancel()
		workers.Wait()
	}
}
