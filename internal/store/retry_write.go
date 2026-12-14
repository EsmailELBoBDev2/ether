package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RetryWrite runs an idempotent background write until it succeeds, the
// database rejects it, or its owner ends the drain. Each attempt has its own
// deadline so an unavailable writer does not hold a connection indefinitely.
func RetryWrite(ctx context.Context, timeout time.Duration, apply func(context.Context) error) error {
	delay := 100 * time.Millisecond
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, timeout)
		err := apply(attempt)
		timedOut := errors.Is(attempt.Err(), context.DeadlineExceeded)
		cancel()
		if err == nil || !IsRetryableWrite(err) && !(timedOut && errors.Is(err, sql.ErrTxDone)) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(2*delay, 500*time.Millisecond)
	}
	return ctx.Err()
}

func IsRetryableWrite(err error) bool {
	return IsWriteContention(err) || IsUnavailable(err)
}
