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

var errDVRBufferFull = errors.New("the offline recording buffer is full")

// A shared recorder keeps up to 160 MB per recording and a quarter of
// effective host/container memory per server, capped at 1 GB. At capacity,
// keep the oldest pieces and wait for the database rather than discard them.
// After 45 seconds, or 15 seconds before lease expiry, stop the attempt.
const (
	dvrBufferPerRecording = 160_000_000
	dvrBufferMax          = 1_000_000_000
	dvrBufferFor          = 45 * time.Second
	dvrBufferLeaseMargin  = 15 * time.Second
)

func dvrDatabaseError(err error) bool {
	var file *os.PathError
	return !errors.As(err, &file) && store.IsTemporary(err)
}

func dvrDatabaseAttempt(ctx context.Context, work func(context.Context) error) error {
	attempt, cancel := context.WithTimeout(ctx, dvrDatabaseWait)
	defer cancel()
	err := work(attempt)
	if errors.Is(err, sql.ErrTxDone) && attempt.Err() != nil {
		return attempt.Err()
	}
	return err
}

func (r *dvrRecorder) recordDatabase(ctx context.Context, held bool, work func(context.Context) error) error {
	if r.databaseAway() {
		return nil
	}
	err := dvrDatabaseAttempt(ctx, work)
	if err == nil || errors.Is(err, ErrDVRNotAllowed) {
		return err
	}
	if held && dvrDatabaseError(err) {
		r.beginOutage()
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

func writeDVRParts(f *os.File, position int64, parts ...[]byte) error {
	for _, part := range parts {
		if len(part) != 0 {
			if _, err := f.Write(part); err != nil {
				return errors.Join(err, f.Truncate(position))
			}
		}
	}
	return nil
}

// writeProgress keeps file bytes and their checkpoint behind the same lease.
// Time out the database before and after file IO, never the file IO itself.
func (r *dvrRecorder) writeProgress(ctx context.Context, f *os.File, rec *dvr.Recording, next dvrProgress, position int64, parts ...[]byte) (bool, error) {
	recovering := r.databaseAway()
	withLease := r.d.store.WithLease
	if recovering && !r.d.s.clustered() {
		withLease = r.d.store.RenewOwnedLease
	}
	saved, appended := *rec, false
	var sent time.Time
	err := retryDVRPostgresWrite(ctx, func(retry bool) error {
		sent = r.d.s.o.Now()
		dbCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
		deadline := time.AfterFunc(dvrDatabaseWait, func() { cancel(context.DeadlineExceeded) })
		defer deadline.Stop()
		defer cancel(nil)
		fileIO := func(work func() error) error {
			if !deadline.Stop() {
				return context.DeadlineExceeded
			}
			defer deadline.Reset(dvrDatabaseWait)
			return work()
		}
		err := withLease(dbCtx, r.lease, dvrLeaseFor, func(tx dvr.LeaseTx) error {
			if r.buffer.expired(r.d.s.o.Now()) {
				return errDVRWriteInterrupted
			}
			if len(parts) != 0 {
				if err := fileIO(func() error {
					if retry {
						if err := f.Truncate(position); err != nil {
							return err
						}
						appended = false
					}
					err := writeDVRParts(f, position, parts...)
					appended = err == nil
					return err
				}); err != nil {
					return err
				}
			}
			err := saveDVRProgress(tx, &saved, next)
			if err == nil && recovering {
				return tx.UpdateJob(&r.job)
			}
			// On a database failure, keep a complete append. The checkpoint
			// may have committed, and a new owner trims an unsaved tail.
			return err
		})
		var file *os.PathError
		if err != nil && errors.Is(context.Cause(dbCtx), context.DeadlineExceeded) && !errors.As(err, &file) {
			return context.DeadlineExceeded
		}
		return err
	})
	if err == nil {
		*rec = saved
		r.leaseSent = sent
		if recovering {
			r.offline.Store(false)
			r.buffer.until = time.Time{}
			r.buffer.full = false
		}
	}
	return appended, err
}

func (r *dvrRecorder) appendWithLease(ctx context.Context, f *os.File, rec *dvr.Recording, prev, next dvrProgress, init, data []byte) error {
	if rec.Capture != nil && r.d.s.o.Database.Down() {
		r.beginOutage()
	}
	if !r.databaseAway() {
		appended, err := r.writeProgress(ctx, f, rec, next, prev.bytes, init, data)
		if err == nil {
			return nil
		}
		if !dvrDatabaseError(err) {
			var file *os.PathError
			if errors.As(err, &file) {
				return err
			}
			return r.interruptDatabase(err)
		}
		if rec.Capture == nil {
			return r.interruptDatabase(err)
		}
		r.beginOutage()
		// An unknown COMMIT may already own these complete bytes.
		if appended {
			return nil
		}
	}
	if r.d.s.clustered() {
		return r.bufferPieces(prev, init, data)
	}
	space := r.d.diskSpace(r.d.settings(), 0)
	if !space.FreeKnown || space.freeShort(int64(len(init))+int64(len(data))) {
		return &os.PathError{Op: "record", Path: f.Name(), Err: syscall.ENOSPC}
	}
	return writeDVRParts(f, prev.bytes, init, data)
}

type dvrOutageBuffer struct {
	until time.Time
	start dvrProgress
	bytes int64
	parts [][]byte
	full  bool
}

func (b dvrOutageBuffer) expired(now time.Time) bool {
	return !b.until.IsZero() && !now.Before(b.until)
}

func (r *dvrRecorder) databaseAway() bool {
	return r.offline.Load() || !r.buffer.until.IsZero()
}

func (r *dvrRecorder) beginOutage() {
	r.retryRelease = true
	if !r.d.s.clustered() {
		r.offline.Store(true)
	} else if r.buffer.until.IsZero() {
		start := r.d.s.o.Now()
		if down := r.d.s.o.Database.State().DownSince; !down.IsZero() && down.Before(start) {
			start = down
		}
		r.buffer.until = r.leaseSent.Add(dvrLeaseFor - dvrBufferLeaseMargin)
		if limit := start.Add(dvrBufferFor); limit.Before(r.buffer.until) {
			r.buffer.until = limit
		}
	}
}

func (r *dvrRecorder) bufferPieces(start dvrProgress, init, data []byte) error {
	if r.buffer.expired(r.d.s.o.Now()) {
		return errDVRWriteInterrupted
	}
	size := int64(len(init)) + int64(len(data))
	for {
		used := r.d.bufferedBytes.Load()
		if r.buffer.bytes+size > dvrBufferPerRecording || used+size > r.d.bufferLimit {
			r.buffer.full = true
			return errDVRBufferFull
		}
		if r.d.bufferedBytes.CompareAndSwap(used, used+size) {
			break
		}
	}
	if r.buffer.bytes == 0 {
		r.buffer.start = start
	}
	piece := make([]byte, int(size))
	copy(piece, init)
	copy(piece[len(init):], data)
	r.buffer.bytes += size
	r.buffer.parts = append(r.buffer.parts, piece)
	return nil
}

func (r *dvrRecorder) releaseBufferedPieces() {
	r.d.bufferedBytes.Add(-r.buffer.bytes)
	r.buffer.bytes, r.buffer.parts = 0, nil
}

func (r *dvrRecorder) saveOfflineProgress(ctx context.Context, user *core.User, file *os.File, rec *dvr.Recording, progress dvrProgress) error {
	if r.buffer.expired(r.d.s.o.Now()) {
		return errDVRWriteInterrupted
	}
	if err := dvrDatabaseAttempt(ctx, func(ctx context.Context) error {
		if err := r.d.s.DVRRecordAccess(ctx, user); err != nil {
			return err
		}
		if r.d.s.clustered() {
			return r.d.s.o.DB.PingContext(ctx)
		}
		return nil
	}); err != nil {
		return err
	}
	if r.buffer.bytes != 0 {
		space := r.d.diskSpace(r.d.settings(), 0)
		if !space.FreeKnown || space.freeShort(r.buffer.bytes) {
			return &os.PathError{Op: "record", Path: file.Name(), Err: syscall.ENOSPC}
		}
	}
	appended, err := r.writeProgress(ctx, file, rec, progress, r.buffer.start.bytes, r.buffer.parts...)
	if appended {
		r.releaseBufferedPieces()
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
