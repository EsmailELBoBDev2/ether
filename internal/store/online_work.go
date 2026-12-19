package store

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// Online work is writing whose size follows the data: a derived-table
// backfill, an upgrade of existing rows, the retirement of an old table.
// None of it may run before the server is listening, and none of it may hold
// the writer for longer than one bounded chunk.
//
// A unit of work is an OnlineStep. Each call does one bounded chunk inside a
// transaction and reports whether anything is left. The work keeps its own
// progress in the database, committed with the chunk, so a step can resume
// after a restart and can run on any node that shares the database.
//
//   - SubmitOnlineWork queues work. It never runs it and never blocks, so it
//     is safe in a request, under a lock and before the server listens.
//   - ServeOnlineWork runs what is queued, one step per background-writer
//     transaction. The server calls it once it is listening.
//   - DrainOnlineWork runs or waits for everything queued. Tests and offline
//     tools use it; a server never does.
type OnlineStep func(ctx context.Context, tx *sql.Tx) (done bool, err error)

// onlineAttempts bounds how often a failing unit is retried before it is
// dropped. Its owner submits it again on its next trigger.
const onlineAttempts = 5

type onlineWork struct {
	mu      sync.Mutex
	order   []string
	steps   map[string]OnlineStep
	running string
	again   bool
	serving bool
	wake    chan struct{}
	changed chan struct{}
}

var onlineWorks sync.Map // *sql.DB -> *onlineWork

func onlineWorkOf(db *sql.DB) *onlineWork {
	if w, ok := onlineWorks.Load(db); ok {
		return w.(*onlineWork)
	}
	w, _ := onlineWorks.LoadOrStore(db, &onlineWork{
		steps: make(map[string]OnlineStep), wake: make(chan struct{}, 1), changed: make(chan struct{}),
	})
	return w.(*onlineWork)
}

// SubmitOnlineWork queues the resumable work named key for db. A key that is
// already queued keeps its place. A key that is running is queued once more,
// because the caller may have committed state the running step has passed.
func SubmitOnlineWork(db *sql.DB, key string, step OnlineStep) {
	if db == nil || key == "" || step == nil {
		return
	}
	w := onlineWorkOf(db)
	w.mu.Lock()
	switch _, queued := w.steps[key]; {
	case key == w.running:
		w.again = true
	case !queued:
		w.order = append(w.order, key)
	}
	w.steps[key] = step
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// ServeOnlineWork runs queued work until ctx ends, one step at a time and in
// turn, so a short unit does not wait for a long one to finish. report
// receives the error of a failed step; it may be nil. A failed unit is
// retried after a growing delay and dropped after onlineAttempts consecutive
// failures.
func ServeOnlineWork(ctx context.Context, db *sql.DB, report func(key string, err error)) {
	if db == nil {
		return
	}
	w := onlineWorkOf(db)
	w.mu.Lock()
	w.serving = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.serving = false
		w.signalLocked()
		w.mu.Unlock()
	}()
	failures := make(map[string]int)
	for ctx.Err() == nil {
		key, step, ok := w.take()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
			}
			continue
		}
		done, err := runOnlineStep(ctx, db, step)
		switch {
		case err == nil && done:
			delete(failures, key)
			w.finish(key, false)
		case err == nil:
			delete(failures, key)
			w.finish(key, true)
		case ctx.Err() != nil:
			w.finish(key, true)
			return
		default:
			if report != nil {
				report(key, err)
			}
			failures[key]++
			if failures[key] >= onlineAttempts {
				delete(failures, key)
				w.finish(key, false)
				continue
			}
			timer := time.NewTimer(time.Second << (failures[key] - 1))
			select {
			case <-ctx.Done():
				timer.Stop()
				w.finish(key, true)
				return
			case <-timer.C:
			}
			w.finish(key, true)
		}
	}
}

// DrainOnlineWork returns once nothing is queued or running for db. Without a
// serving loop it runs the queue in the caller and returns the first error;
// the failed unit is dropped.
func DrainOnlineWork(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	w := onlineWorkOf(db)
	for {
		w.mu.Lock()
		if len(w.order) == 0 && w.running == "" {
			w.mu.Unlock()
			return nil
		}
		if w.serving || w.running != "" {
			changed := w.changed
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
			}
			continue
		}
		key, step := w.takeLocked()
		w.mu.Unlock()
		done, err := runOnlineStep(ctx, db, step)
		w.finish(key, err == nil && !done)
		if err != nil {
			return err
		}
	}
}

func runOnlineStep(ctx context.Context, db *sql.DB, step OnlineStep) (bool, error) {
	var done bool
	err := RunBackgroundTx(ctx, db, func(tx *sql.Tx) error {
		var err error
		done, err = step(ctx, tx)
		return err
	})
	if err != nil {
		return false, err
	}
	// A long run of chunks must not leave the WAL to the next reader. The
	// runtime checkpointer reports its own errors.
	_ = CheckpointBulkWrite(ctx, db)
	return done, nil
}

func (w *onlineWork) take() (string, OnlineStep, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running != "" || len(w.order) == 0 {
		return "", nil, false
	}
	key, step := w.takeLocked()
	return key, step, true
}

func (w *onlineWork) takeLocked() (string, OnlineStep) {
	key := w.order[0]
	w.order = w.order[1:]
	w.running, w.again = key, false
	return key, w.steps[key]
}

// finish releases key and queues it again when it has more to do, or when it
// was submitted while it ran.
func (w *onlineWork) finish(key string, more bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = ""
	if more || w.again {
		w.order = append(w.order, key)
	} else {
		delete(w.steps, key)
	}
	w.again = false
	w.signalLocked()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *onlineWork) signalLocked() {
	close(w.changed)
	w.changed = make(chan struct{})
}
