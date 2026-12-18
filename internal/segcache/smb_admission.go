package segcache

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"
)

// refreshSMBCap measures outside both the file allocation lock and the DB
// transaction. Subsequent admissions use the same published cap on all nodes.
func (s *sharedCache) refreshSMBCap(incoming int64) error {
	c := s.c
	c.floorMu.Lock()
	disk := c.diskFn
	c.floorMu.Unlock()
	if disk == nil {
		disk = s.smb.diskUsage
	}
	return c.segmentAdmission.refresh(incoming, func() (admissionLimit, int64, error) {
		ctx, cancel := s.context()
		defer cancel()
		var used, removed, generation int64
		err := s.db.QueryRowContext(ctx, `SELECT used,disk_removed,disk_generation FROM segcache_pool WHERE id=1`).
			Scan(&used, &removed, &generation)
		if err != nil {
			return admissionLimit{}, 0, err
		}
		limit, err := volumeLimit(disk, used)
		if err != nil {
			return admissionLimit{}, 0, err
		}
		err = s.tx(ctx, func(tx *sql.Tx) error {
			var currentRemoved, currentGeneration, currentCap int64
			if err := tx.QueryRowContext(ctx, `SELECT disk_removed,disk_generation,disk_cap FROM segcache_pool WHERE id=1`).
				Scan(&currentRemoved, &currentGeneration, &currentCap); err != nil {
				return err
			}
			if generation != currentGeneration {
				limit.cap = currentCap
				return nil
			}
			// Credit neither files awaiting unlink at the start of the
			// sample nor space reclaimed while the stat was in flight.
			limit.cap = max(limit.cap-(currentRemoved-removed), 0)
			_, err := tx.ExecContext(ctx, `UPDATE segcache_pool SET disk_cap=?,disk_generation=disk_generation+1 WHERE id=1`, limit.cap)
			return err
		})
		return limit, used, err
	})
}

type smbRoom struct {
	resident, pending, reclaiming, cap int64
}

func (s *sharedCache) smbRoom(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (smbRoom, error) {
	var room smbRoom
	// Expired leases may have left a file behind. Heartbeat debits the
	// cap before dropping an expired lease or an unfinished reclaim.
	err := q.QueryRowContext(ctx, `SELECT used,
		(SELECT COALESCE(SUM(bytes),0) FROM segcache_writes),
		(SELECT COALESCE(SUM(bytes),0) FROM segcache_reclaim),disk_cap
		FROM segcache_pool WHERE id=1`).
		Scan(&room.resident, &room.pending, &room.reclaiming, &room.cap)
	return room, err
}

func (s *sharedCache) claimSMBSegment(size, files int64) (lease string, diskShort, budgetShort int64, err error) {
	budget := s.c.MediaFileCapacity()
	ctx, cancel := s.context()
	defer cancel()
	err = s.tx(ctx, func(tx *sql.Tx) error {
		room, err := s.smbRoom(ctx, tx)
		if err != nil {
			return err
		}
		physical, err := sumSizes(room.resident, room.pending, room.reclaiming, size)
		if err != nil {
			return err
		}
		budgetUse, err := sumSizes(room.resident, room.pending, files, size)
		if err != nil {
			return err
		}
		s.c.segmentAdmission.headroom.Store(room.cap - physical)
		diskShort, budgetShort = max(physical-room.cap, 0), max(budgetUse-budget, 0)
		if diskShort > 0 || budgetShort > 0 {
			s.localFileBudgetCharge.Store(room.resident + room.pending)
			return ErrPoolFull
		}
		lease = randomName()
		_, err = tx.ExecContext(ctx, `INSERT INTO segcache_writes(id,bytes,expires) VALUES(?,?,`+s.nowSQL()+`+600)`, lease, size)
		if err == nil {
			s.localFileBudgetCharge.Store(room.resident + room.pending + size)
		}
		return err
	})
	return lease, diskShort, budgetShort, err
}

func (s *sharedCache) reserveSMBSegment(files FilePool, size int64) (string, error) {
	if size > s.c.MediaFileCapacity() {
		return "", ErrTooLarge
	}
	if err := s.refreshSMBCap(size); err != nil {
		return "", err
	}
	retained, reserved := int64(0), int64(0)
	if files != nil && s.c.MediaFileCapacity() != math.MaxInt64 {
		var err error
		retained, reserved, err = files.FileUsage()
		if err != nil {
			return "", err
		}
	}
	lease, disk, budget, err := s.claimSMBSegment(size, retained+reserved)
	if !errors.Is(err, ErrPoolFull) {
		return lease, err
	}
	freed, err := s.c.evictSegmentsBefore(max(disk, budget), time.Time{}, true)
	if err != nil {
		return "", err
	}
	if freed < disk {
		return "", ErrPoolFull
	}
	if shortage := budget - freed; shortage > 0 && files != nil {
		err = files.WithAllocation(func(_, _ int64, candidates FileCandidates) error {
			_, err := evictWholeFiles(shortage, candidates)
			return err
		})
		if err != nil {
			return "", err
		}
		retained, reserved, err = files.FileUsage()
		if err != nil {
			return "", err
		}
	}
	lease, _, _, err = s.claimSMBSegment(size, retained+reserved)
	return lease, err
}

func evictWholeFiles(need int64, candidates FileCandidates) (int64, error) {
	if need <= 0 || candidates == nil {
		return 0, nil
	}
	files, err := candidates()
	if err != nil {
		return 0, err
	}
	var freed int64
	for _, file := range files {
		n, err := file.Evict()
		if err != nil {
			return freed, err
		}
		freed += n
		if freed >= need {
			break
		}
	}
	return freed, nil
}

// trimRemoteBudget is only called before acquiring the local file pool
// lock. This lets a local file admission reclaim a full remote budget.
func (c *Cache) trimRemoteBudget(files FilePool, incoming int64) error {
	budget := c.MediaFileCapacity()
	if budget == math.MaxInt64 {
		c.shared.localFileBudgetCharge.Store(0)
		return nil
	}
	used, pending, err := c.segmentAllocation()
	if err != nil {
		return err
	}
	retained, reserved, err := files.FileUsage()
	if err != nil {
		return err
	}
	total, err := sumSizes(used, pending, retained, reserved, incoming)
	if err != nil {
		return err
	}
	c.shared.localFileBudgetCharge.Store(used + pending)
	if total > budget && used > 0 {
		if _, err := c.evictSegmentsBefore(total-budget, time.Time{}, true); err != nil {
			return err
		}
		used, pending, err := c.segmentAllocation()
		if err == nil {
			c.shared.localFileBudgetCharge.Store(used + pending)
		}
		return err
	}
	return nil
}

func (s *sharedCache) trimDiskSpace(watermarked bool) error {
	if err := s.refreshSMBCap(0); err != nil {
		return err
	}
	ctx, cancel := s.context()
	defer cancel()
	room, err := s.smbRoom(ctx, s.db)
	if err != nil {
		return err
	}
	shortage := room.resident + room.pending + room.reclaiming - room.cap
	if budget := s.c.MediaFileCapacity(); watermarked && budget < math.MaxInt64 && room.resident >= highWatermark(budget) {
		if room.resident > budget || s.c.hasMultipleSegments() {
			shortage = max(shortage, room.resident-lowWatermark(budget))
		}
	}
	if shortage > 0 {
		if _, err := s.c.evictSegmentsBefore(shortage, time.Time{}, false); err != nil {
			return err
		}
		room, err = s.smbRoom(ctx, s.db)
	}
	if err == nil && s.c.MediaFileCapacity() != math.MaxInt64 {
		s.localFileBudgetCharge.Store(room.resident + room.pending)
	}
	return err
}

// Expired allocations may remain on disk after a crash. Move their charge
// from the lease ledger into the cap in the same transaction. A later
// volume measurement will count the actual bytes on disk again.
func (s *sharedCache) retireSMBAllocations(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var now int64
		if err := tx.QueryRowContext(ctx, `SELECT `+s.nowSQL()).Scan(&now); err != nil {
			return err
		}
		cutoff := now - reclaimStale
		var expired int64
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT COALESCE(SUM(bytes),0) FROM segcache_writes WHERE expires<=?) +
			(SELECT COALESCE(SUM(bytes),0) FROM segcache_reclaim WHERE at<=?)`, now, cutoff).Scan(&expired); err != nil {
			return err
		}
		if expired == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE segcache_pool SET
			disk_cap=CASE WHEN disk_cap>? THEN disk_cap-? ELSE 0 END,
			disk_generation=disk_generation+1 WHERE id=1`, expired, expired); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM segcache_writes WHERE expires<=?`, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM segcache_reclaim WHERE at<=?`, cutoff)
		return err
	})
}
