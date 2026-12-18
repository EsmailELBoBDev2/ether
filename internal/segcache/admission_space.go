package segcache

import (
	"errors"
	"sync"
	"sync/atomic"
)

// A usage cap represents free bytes above the reserve plus accounted bytes
// already on disk. Admissions compare it with current usage and leases, so
// writes consume headroom and successful evictions give it back.
type admissionLimit struct {
	cap, stride int64
}

type admissionSpace struct {
	sampleMu sync.Mutex
	limit    atomic.Pointer[admissionLimit]
	headroom atomic.Int64
	traffic  atomic.Int64
}

func (m *admissionSpace) reset() {
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	m.limit.Store(nil)
	m.traffic.Store(0)
}

// Refresh is driven by allocation bytes near the floor, including rejected
// writes. Cache churn at the floor cannot cause one stat call per segment.
func (m *admissionSpace) refresh(incoming int64, measure func() (admissionLimit, int64, error)) error {
	p := m.limit.Load()
	if p != nil {
		m.traffic.Add(max(incoming, 1))
		if m.headroom.Load()-incoming > p.stride || m.traffic.Load() < p.stride {
			return nil
		}
	}
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	if m.limit.Load() != p {
		return nil
	}
	next, used, err := measure()
	if err != nil {
		// Retain the previous conservative cap on measurement failure.
		m.traffic.Store(0)
		return err
	}
	m.headroom.Store(next.cap - used)
	m.traffic.Store(0)
	m.limit.Store(&next)
	return nil
}

func (m *admissionSpace) shortfall(projected int64) int64 {
	p := m.limit.Load()
	if p == nil {
		return 0
	}
	m.headroom.Store(p.cap - projected)
	return max(projected-p.cap, 0)
}

func volumeLimit(disk DiskUsageFunc, used int64) (admissionLimit, error) {
	total, free, err := disk()
	if err != nil {
		return admissionLimit{}, err
	}
	if total <= 0 {
		return admissionLimit{}, errors.New("cannot measure media cache volume")
	}
	floor := MinFreeBytes(total)
	return admissionLimit{
		cap:    max(used+min(max(free, 0), max(total-used, 0))-floor, 0),
		stride: min(64<<20, max(floor/4, 1)),
	}, nil
}

func (c *Cache) fileVolume() (DiskUsageFunc, *admissionSpace, bool) {
	c.floorMu.Lock()
	defer c.floorMu.Unlock()
	if c.fileDiskFn != nil {
		return c.fileDiskFn, &c.fileAdmission, true
	}
	return c.diskFn, &c.segmentAdmission, false
}

// PrepareFileRoom runs before the blob allocation lock is taken. The
// allocation callback below it only compares the published byte cap.
func (c *Cache) PrepareFileRoom(incoming int64) error {
	if c.shared != nil {
		if fallback := c.shared.localFallback(); fallback != nil {
			return fallback.PrepareFileRoom(incoming)
		}
	}
	disk, meter, separate := c.fileVolume()
	if disk == nil {
		return nil
	}
	c.mu.Lock()
	files := c.files
	c.mu.Unlock()
	if files == nil {
		return nil
	}
	if err := meter.refresh(incoming, func() (admissionLimit, int64, error) {
		resident, pending, err := files.FileUsage()
		if err != nil {
			return admissionLimit{}, 0, err
		}
		if !separate {
			segments, err := c.segmentResident()
			if err != nil {
				return admissionLimit{}, 0, err
			}
			resident += segments
		}
		limit, err := volumeLimit(disk, resident)
		return limit, resident + pending, err
	}); err != nil {
		return err
	}
	if separate && c.shared.ready.Load() {
		if err := c.trimRemoteBudget(files, incoming); err != nil {
			c.logger.Debug("NAS media budget", "err", err)
		}
	}
	return nil
}

func (c *Cache) segmentResident() (int64, error) {
	if c.shared != nil {
		// Use the committed tally as the baseline. Files waiting for
		// unlink and in-flight writes will be charged at admission.
		used, _, err := c.segmentAllocation()
		return used, err
	}
	return c.localUsed()
}
