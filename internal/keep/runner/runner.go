// Package runner drives read-only Keep matching under cluster leadership.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/cluster"
	"github.com/braedonsaunders/ether/internal/keep"
)

type Publication func(context.Context, *keep.Store, keep.Job) error

// Step must honor cancellation. Return local writes in Result.Publish so
// the runner can commit them with the decision using the latest lease.
type Step interface {
	Run(context.Context, keep.Job) Result
}

type Runner struct {
	Store   *keep.Store
	Cluster cluster.Cluster
	// NewPass allows all jobs in a due page to share one inventory.
	NewPass func() Step
}

const pollEvery = 5 * time.Second

func (r Runner) Run(ctx context.Context) {
	r.Cluster.RunAsLeader(ctx, "keep", func(ctx context.Context) {
		w := worker{store: r.Store, node: r.Cluster.Self().ID}
		if r.Cluster.Mode() == cluster.ModePostgres {
			w.epoch = r.Cluster.Epoch()
			if w.epoch == 0 {
				return
			}
		}
		ticker := time.NewTicker(pollEvery)
		defer ticker.Stop()
		started := false
		for ctx.Err() == nil {
			if !started {
				// RunAsLeader has joined the last term, including its step.
				if _, err := w.store.Requeue(ctx, w.node); err != nil {
					report(ctx, err)
				} else {
					started = true
				}
			}
			if started {
				report(ctx, w.pass(ctx, r.NewPass))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func report(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil && !errors.Is(err, keep.ErrStale) {
		slog.Warn("keep runner", "error", err)
	}
}

type worker struct {
	store *keep.Store
	node  string
	epoch int64
}

func (w worker) pass(ctx context.Context, newPass func() Step) error {
	if _, err := w.store.RequeueExpired(ctx); err != nil {
		return err
	}
	jobs, err := w.store.DueJobs(ctx, 64)
	if err != nil || len(jobs) == 0 {
		return err
	}
	step := newPass()
	for _, j := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		leased, err := w.advance(ctx, j, claim, Result{})
		if err != nil {
			report(ctx, err)
			continue
		}
		if leased.Status != keep.JobRunning {
			continue
		}
		poll, heartbeat := time.NewTicker(pollEvery), time.NewTicker(renewEvery)
		err = w.run(ctx, leased, step, poll.C, heartbeat.C)
		poll.Stop()
		heartbeat.Stop()
		report(ctx, err)
	}
	return nil
}

func (w worker) advance(ctx context.Context, j keep.Job, a action, r Result) (keep.Job, error) {
	return w.store.Advance(ctx, j, w.node, w.epoch, func(tx *keep.Store, current keep.Job, now time.Time, valid bool) (keep.Job, error) {
		next, ok := transition(current, event{action: a, node: w.node, now: now, current: valid, result: r, jitter: rand.Float64()})
		if !ok {
			return keep.Job{}, keep.ErrStale
		}
		if valid && a == finish && r.Publish != nil {
			if err := r.Publish(ctx, tx, current); err != nil {
				return keep.Job{}, err
			}
		}
		return next, nil
	})
}

// Only this goroutine writes job progress. Always drain the step before
// handing control back to the leadership loop.
func (w worker) run(ctx context.Context, j keep.Job, step Step, poll, heartbeat <-chan time.Time) error {
	child, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan Result, 1)
	input := j
	input.Attempts = slices.Clone(j.Attempts)
	go func() { done <- step.Run(child, input) }()
	var err error
	for err == nil {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-poll:
			err = w.store.CheckLease(ctx, j)
		case <-heartbeat:
			j, err = w.advance(ctx, j, renew, Result{})
			if err == nil && j.Status != keep.JobRunning {
				err = keep.ErrStale
			}
		case r := <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, err = w.advance(ctx, j, finish, r)
			return err
		}
	}
	stop()
	<-done
	return err
}
