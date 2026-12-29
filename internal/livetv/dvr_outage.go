package livetv

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
	"github.com/braedonsaunders/ether/internal/store"
)

const dvrDatabaseWait = 2 * time.Second

func dvrDatabaseError(err error) bool {
	var file *os.PathError
	return !errors.As(err, &file) && store.IsTemporary(err)
}

// A synchronous file operation on a shared volume keeps the original
// transaction fence. Only a configured standalone recorder can time it out.
func (r *dvrRecorder) localDatabaseAttempt(ctx context.Context, local bool, work func(context.Context) error) error {
	if !local {
		return work(ctx)
	}
	attempt, cancel := context.WithTimeout(ctx, dvrDatabaseWait)
	defer cancel()
	err := work(attempt)
	if errors.Is(err, sql.ErrTxDone) && attempt.Err() != nil {
		return attempt.Err()
	}
	return err
}

func (r *dvrRecorder) recordDatabase(ctx context.Context, local bool, work func(context.Context) error) error {
	if r.offline.Load() {
		return nil
	}
	err := r.localDatabaseAttempt(ctx, local, work)
	if err == nil || errors.Is(err, ErrDVRNotAllowed) {
		return err
	}
	if local && dvrDatabaseError(err) {
		r.retryRelease = true
		r.offline.Store(true)
		return nil
	}
	return r.interruptDatabase(err)
}

func (r *dvrRecorder) interruptDatabase(err error) error {
	if errors.Is(err, dvr.ErrLeaseLost) || errors.Is(err, errDVRWriteInterrupted) {
		return err
	}
	if dvrDatabaseError(err) {
		r.retryRelease = true
	}
	return fmt.Errorf("%w: %w", errDVRWriteInterrupted, err)
}

func writeDVRParts(f *os.File, position int64, init, data []byte) error {
	for _, part := range [][]byte{init, data} {
		if len(part) != 0 {
			if _, err := f.Write(part); err != nil {
				return errors.Join(err, f.Truncate(position))
			}
		}
	}
	return nil
}

func (r *dvrRecorder) appendWithLease(ctx context.Context, f *os.File, rec *dvr.Recording, prev, next dvrProgress, init, data []byte) error {
	bg := context.WithoutCancel(ctx)
	local := !r.d.s.clustered() && rec.Capture != nil
	if !local || !r.offline.Load() {
		saved := *rec
		appended := false
		err := retryDVRPostgresWrite(ctx, func(retry bool) error {
			return r.localDatabaseAttempt(bg, local, func(ctx context.Context) error {
				return r.d.store.WithLease(ctx, r.lease, 0, func(tx dvr.LeaseTx) error {
					if retry {
						if err := f.Truncate(prev.bytes); err != nil {
							return err
						}
						appended = false
					}
					if err := writeDVRParts(f, prev.bytes, init, data); err != nil {
						return err
					}
					appended = true
					if err := saveDVRProgress(tx, &saved, next); err != nil {
						if local && dvrDatabaseError(err) {
							return err
						}
						if truncateErr := f.Truncate(prev.bytes); truncateErr != nil {
							return truncateErr
						}
						return err
					}
					return nil
				})
			})
		})
		if err == nil {
			*rec = saved
			return nil
		}
		if !dvrDatabaseError(err) {
			return err
		}
		if !local {
			return r.interruptDatabase(err)
		}
		r.retryRelease = true
		r.offline.Store(true)
		// COMMIT may have reached the database before the connection broke.
		// Keep a complete append and checkpoint it again after reconnecting.
		if appended {
			return nil
		}
	}
	set := r.d.settings()
	space := r.d.diskSpace(set, 0)
	if !space.FreeKnown || space.freeShort(int64(len(init))+int64(len(data))) {
		return &os.PathError{Op: "record", Path: f.Name(), Err: syscall.ENOSPC}
	}
	return writeDVRParts(f, prev.bytes, init, data)
}

func (r *dvrRecorder) saveOfflineProgress(ctx context.Context, user *core.User, rec *dvr.Recording, progress dvrProgress) error {
	saved := *rec
	err := r.localDatabaseAttempt(ctx, true, func(ctx context.Context) error {
		if err := r.d.s.DVRRecordAccess(ctx, user); err != nil {
			return err
		}
		return r.d.store.RenewOwnedLease(ctx, r.lease, dvrLeaseFor, func(tx dvr.LeaseTx) error {
			if err := saveDVRProgress(tx, &saved, progress); err != nil {
				return err
			}
			return tx.UpdateJob(&r.job)
		})
	})
	if err == nil {
		*rec = saved
		r.offline.Store(false)
	}
	return err
}

func (r *dvrRecorder) waitForDatabase(ctx context.Context, work func(context.Context) error) error {
	for ctx.Err() == nil {
		err := work(ctx)
		if !dvrDatabaseError(err) {
			return err
		}
		r.retryRelease = true
		if !r.d.s.clustered() {
			r.offline.Store(true)
		}
		r.wait(ctx, time.Second, r.d.s.o.Now().Add(time.Second))
	}
	return ctx.Err()
}

// Give active standalone attempts the first renewal after an outage, before
// scheduling queries can treat an expired lease as an abandoned recording.
func (d *dvrRuntime) renewOfflineClaims(ctx context.Context) bool {
	if d.s.clustered() {
		return true
	}
	d.mu.Lock()
	var attempts []dvr.Lease
	for _, r := range d.active {
		if r.offline.Load() {
			attempts = append(attempts, r.lease)
		}
	}
	d.mu.Unlock()
	for _, lease := range attempts {
		read, cancel := context.WithTimeout(ctx, dvrDatabaseWait)
		err := d.store.RenewOwnedLease(read, lease, dvrLeaseFor, nil)
		cancel()
		if err != nil && !errors.Is(err, dvr.ErrLeaseLost) {
			return false
		}
	}
	return true
}
