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

// A shared recording buffers up to 96 MB (256 MB per server), for up to
// 45 seconds and never inside the final 15 seconds of its lease. Crossing
// either ceiling stops capture without finishing the job.
const (
	dvrBufferPerRecording = 96_000_000
	dvrBufferPerServer    = 256_000_000
	dvrBufferFor          = 45 * time.Second
	dvrBufferLeaseMargin  = 15 * time.Second
)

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

func (r *dvrRecorder) recordDatabase(ctx context.Context, held bool, work func(context.Context) error) error {
	if r.databaseAway() {
		return nil
	}
	err := r.localDatabaseAttempt(ctx, held, work)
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

// writeProgress keeps the piece and its checkpoint behind the same lease.
func (r *dvrRecorder) writeProgress(ctx context.Context, f *os.File, rec *dvr.Recording, next dvrProgress, position int64, parts ...[]byte) (bool, error) {
	clustered, recovering := r.d.s.clustered(), r.databaseAway()
	withLease, renew := r.d.store.WithLease, time.Duration(0)
	if recovering {
		renew = dvrLeaseFor
		if !clustered {
			withLease = r.d.store.RenewOwnedLease
		}
	}
	saved, appended := *rec, false
	sent := r.d.s.o.Now()
	err := retryDVRPostgresWrite(ctx, func(retry bool) error {
		return r.localDatabaseAttempt(context.WithoutCancel(ctx), len(parts) == 0 || !clustered && rec.Capture != nil, func(ctx context.Context) error {
			return withLease(ctx, r.lease, renew, func(tx dvr.LeaseTx) error {
				if r.buffer.expired(r.d.s.o.Now()) {
					return errDVRWriteInterrupted
				}
				if len(parts) != 0 {
					if retry {
						if err := f.Truncate(position); err != nil {
							return err
						}
						appended = false
					}
					if err := writeDVRParts(f, position, parts...); err != nil {
						return err
					}
					appended = true
				}
				err := saveDVRProgress(tx, &saved, next)
				if err != nil && len(parts) != 0 && (rec.Capture == nil || !dvrDatabaseError(err)) {
					if trimErr := f.Truncate(position); trimErr != nil {
						return trimErr
					}
					appended = false
				}
				if err == nil && recovering {
					return tx.UpdateJob(&r.job)
				}
				return err
			})
		})
	})
	if err == nil {
		*rec = saved
		if recovering {
			r.leaseSent = sent
			r.offline.Store(false)
			r.buffer.until = time.Time{}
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
		if !dvrDatabaseError(err) {
			return err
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
	size := int64(cap(init)) + int64(cap(data))
	if r.buffer.expired(r.d.s.o.Now()) || r.buffer.bytes+size > dvrBufferPerRecording {
		return errDVRWriteInterrupted
	}
	if r.d.bufferedBytes.Add(size) > dvrBufferPerServer {
		r.d.bufferedBytes.Add(-size)
		return errDVRWriteInterrupted
	}
	if r.buffer.bytes == 0 {
		r.buffer.start = start
	}
	r.buffer.bytes += size
	r.buffer.parts = append(r.buffer.parts, init, data)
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
	if err := r.localDatabaseAttempt(ctx, true, func(ctx context.Context) error {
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
