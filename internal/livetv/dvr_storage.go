package livetv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/datafs"
	"github.com/braedonsaunders/ether/internal/livetv/dvr"
)

const (
	dvrStorageEvery  = 5 * time.Minute
	dvrEvictionLimit = 256
	// dvrDiskFloor stops a recording before the disk is completely full.
	dvrDiskFloor = int64(512) << 20
	// dvrBytesPerSecond estimates a recording's size before it starts
	// (8 Mbit/s, a high-bitrate HD channel).
	dvrBytesPerSecond = int64(1) << 20
)

// dvrDiskUsage reads the volume holding the recordings; tests replace it.
var dvrDiskUsage = datafs.Usage

// dvrSpace is the recordings folder's use and the disk's free space.
type dvrSpace struct {
	Used      int64 `json:"usedBytes"`
	Free      int64 `json:"freeBytes"`
	FreeKnown bool  `json:"freeKnown"`
	MaxBytes  int64 `json:"maxBytes"`
	MinFree   int64 `json:"minFreeBytes"`

	// Recordings is how many recordings the folder holds (storage view).
	Recordings int64 `json:"recordings"`
}

func (d *dvrRuntime) diskSpace(set DVRSettings, used int64) dvrSpace {
	sp := dvrSpace{Used: used, MaxBytes: set.MaxBytes, MinFree: set.MinFreeBytes}
	dir := set.Dir
	for dir != "" {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if _, free, err := dvrDiskUsage(dir); err == nil {
		sp.Free, sp.FreeKnown = free, true
	}
	return sp
}

// short reports whether need more bytes would break a limit.
func (sp dvrSpace) short(need int64) bool {
	if sp.MaxBytes > 0 && sp.Used+need > sp.MaxBytes {
		return true
	}
	return sp.freeShort(need)
}

func (sp dvrSpace) freeShort(need int64) bool {
	return sp.FreeKnown && sp.Free-need < max(sp.MinFree, dvrDiskFloor)
}

// cleanStorage only selects eviction candidates while storage is short.
func (d *dvrRuntime) cleanStorage(ctx context.Context, need int64) (dvrSpace, error) {
	set := d.settings()
	totals, err := d.store.Totals(ctx, 0)
	if err != nil {
		return dvrSpace{}, err
	}
	sp := d.diskSpace(set, totals.Bytes)
	removed := 0
	for _, watchedFirst := range []bool{true, false} {
		if watchedFirst && d.watched == nil {
			continue
		}
		var cursor dvr.Recording
		for removed < dvrEvictionLimit && sp.short(need) {
			recs, err := d.store.EvictionBatch(ctx, cursor)
			if err != nil {
				return sp, err
			}
			if len(recs) == 0 {
				break
			}
			cursor = recs[len(recs)-1]
			for _, rec := range recs {
				if removed == dvrEvictionLimit || !sp.short(need) {
					break
				}
				if seen, _ := dvr.WatchedState(d.watched, rec); seen != watchedFirst {
					continue
				}
				if d.removeRecording(ctx, set.Dir, rec, "space was needed", false) == nil {
					removed++
					sp = d.diskSpace(set, sp.Used-rec.SizeBytes)
				}
			}
		}
	}
	return sp, nil
}

// removeRecording deletes a recording's file and row. A file outside the
// recordings folder (the folder was moved) is never touched or evicted.
func (d *dvrRuntime) removeRecording(ctx context.Context, dir string, r dvr.Recording, why string, owner bool) error {
	if !dvrInside(dir, r.Path) {
		return os.ErrPermission
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(dir, r.Path)
	if err != nil {
		return err
	}
	err = d.store.DeleteRecordingFile(ctx, r.ID, owner, func() error {
		for _, p := range []string{rel, rel + dvrPartialSuffix} {
			if err := root.Remove(p); err != nil && !os.IsNotExist(err) {
				d.s.logger().Warn("dvr cannot delete recording", "path", r.Path, "error", err)
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for parent := filepath.Dir(rel); parent != "."; parent = filepath.Dir(parent) {
		if root.Remove(parent) != nil {
			break
		}
	}
	d.s.logger().Info("dvr recording deleted", "path", r.Path, "reason", why)
	d.recordingsChanged()
	return nil
}

// preflight makes room for a job about to start. It returns a reason when
// the job cannot record at all.
func (d *dvrRuntime) preflight(ctx context.Context, j dvr.Job) string {
	d.storageMu.Lock()
	defer d.storageMu.Unlock()
	start, end := j.Window()
	now := d.s.o.Now()
	if !now.Before(end) {
		return "the recording time has passed"
	}
	if start.Before(now) {
		start = now
	}
	reservation := max(0, int64(end.Sub(start)/time.Second)) * dvrBytesPerSecond
	need := reservation
	for _, existing := range d.reserved {
		need += existing
	}
	sp, err := d.cleanStorage(ctx, need)
	if err != nil {
		return "could not check recording space"
	}
	switch {
	case sp.MaxBytes > 0 && sp.Used+need > sp.MaxBytes:
		return "the recordings folder is full"
	case !sp.FreeKnown || sp.freeShort(need):
		return "the disk is full"
	}
	if !d.s.o.Now().Before(end) {
		return "the recording time has passed"
	}
	d.reserved[j.ID] = reservation
	return ""
}

// diskFull is checked while recording: it frees space if it can and
// reports whether the recording must stop.
func (d *dvrRuntime) diskFull(ctx context.Context, jobID string, bytesWritten int64) bool {
	d.storageMu.Lock()
	defer d.storageMu.Unlock()
	d.reserved[jobID] = max(0, d.reserved[jobID]-bytesWritten)
	sp, err := d.cleanStorage(ctx, 0)
	return err != nil || !sp.FreeKnown || sp.short(0)
}

// applyRuleRetention deletes the recordings one rule's keep policy no longer
// keeps, reading that rule's recordings only.
func (d *dvrRuntime) applyRuleRetention(ctx context.Context, rule dvr.Rule) error {
	switch rule.Keep.Mode {
	case dvr.KeepLatest, dvr.KeepDays, dvr.KeepUntilWatched:
	default:
		// "all" and "until space is needed" never expire a recording.
		return nil
	}
	d.storageMu.Lock()
	defer d.storageMu.Unlock()
	delete(d.watchedCursor, rule.ID)
	_, err := d.applyRuleRetentionLocked(ctx, rule)
	return err
}

func (d *dvrRuntime) applyRuleRetentionLocked(ctx context.Context, rule dvr.Rule) (bool, error) {
	policy := dvr.RetentionPolicy{Keep: rule.Keep, Now: d.s.o.Now()}
	var cursor dvr.Recording
	if rule.Keep.Mode == dvr.KeepUntilWatched {
		cursor = d.watchedCursor[rule.ID]
	}
	recs, err := d.store.RetentionBatch(ctx, rule, policy, cursor)
	if err != nil {
		return false, err
	}
	if rule.Keep.Mode == dvr.KeepUntilWatched {
		if len(recs) == dvr.RetentionBatchSize {
			d.watchedCursor[rule.ID] = recs[len(recs)-1]
		} else {
			delete(d.watchedCursor, rule.ID)
		}
	}
	dir := d.settings().Dir
	removed := 0
	for _, rec := range recs {
		if rule.Keep.Mode == dvr.KeepUntilWatched {
			seen, at := dvr.WatchedState(d.watched, rec)
			if !policy.Expired(rec, 0, seen, at) {
				continue
			}
		}
		if err := d.removeRecording(ctx, dir, rec, "its rule no longer keeps it", false); err == nil {
			removed++
		} else if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	return len(recs) == dvr.RetentionBatchSize && removed > 0, nil
}

// sweepStorage applies timed retention to a bounded batch per rule.
func (d *dvrRuntime) sweepStorage(ctx context.Context) error {
	d.storageMu.Lock()
	defer d.storageMu.Unlock()
	rules, err := d.store.TimedRules(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if _, err := d.applyRuleRetentionLocked(ctx, rule); err != nil {
			return err
		}
	}
	_, err = d.cleanStorage(ctx, 0)
	return err
}

// processLatest handles only rules with pending work from a save or finish.
func (d *dvrRuntime) processLatest(ctx context.Context) error {
	work, err := d.store.PendingLatest(ctx)
	if err != nil {
		return err
	}
	for _, item := range work {
		d.storageMu.Lock()
		rule, err := d.store.Rule(ctx, item.RuleID)
		more := false
		if err == nil && rule.Keep.Mode == dvr.KeepLatest {
			more, err = d.applyRuleRetentionLocked(ctx, rule)
		}
		d.storageMu.Unlock()
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
		if !more {
			if err := d.store.AckLatest(ctx, item); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *dvrRuntime) releaseSpace(jobID string) {
	d.storageMu.Lock()
	delete(d.reserved, jobID)
	d.storageMu.Unlock()
}
