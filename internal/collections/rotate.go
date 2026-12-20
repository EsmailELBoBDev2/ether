package collections

import (
	"context"
	"hash/fnv"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/schedule"
)

func rotatingCollection(spec core.CollectionSpec) bool {
	return spec.Rotate != nil && spec.Rotate.Size > 0
}

// rotate picks the subset of keys shown in the current period. Over one
// cycle (ceil(n/size) periods) every member is shown exactly once; each
// cycle uses a fresh deterministic shuffle, and within a window titles keep
// the collection's order. The result depends only on (id, keys, period),
// so every request in a period sees the same subset.
func rotate(keys []core.RatingKey, size int, every, id string, now time.Time) []core.RatingKey {
	n := len(keys)
	if size <= 0 || n <= size {
		return keys
	}
	period := periodIndex(every, now)
	windows := (n + size - 1) / size
	cycle := period / int64(windows)
	slot := int(period % int64(windows))

	h := fnv.New64a()
	h.Write([]byte(id))
	seed := h.Sum64() ^ uint64(cycle)*0x9e3779b97f4a7c15
	perm := rand.New(rand.NewPCG(seed, uint64(cycle))).Perm(n)

	start := slot * size
	end := start + size
	if end > n {
		// The last window of a cycle is topped up from the start so every
		// period shows a full set.
		end = n
	}
	picked := append([]int(nil), perm[start:end]...)
	for i := 0; len(picked) < size && i < start; i++ {
		picked = append(picked, perm[i])
	}
	sort.Ints(picked) // keep the collection's own order
	out := make([]core.RatingKey, len(picked))
	for i, p := range picked {
		out[i] = keys[p]
	}
	return out
}

// periodIndex counts days or weeks since the Unix epoch in local time.
func periodIndex(every string, now time.Time) int64 {
	_, off := now.Zone()
	days := (now.Unix() + int64(off)) / 86400
	if every == "weekly" {
		// Weeks start on Monday (1970-01-01 was a Thursday).
		return (days + 3) / 7
	}
	return days
}

// ---------------------------------------------------------------------------
// Scheduler

// Run refreshes scheduled collections until ctx ends: anything never built
// or edited since its last build right away, then hourly/daily/weekly per
// spec. Live collections are refreshed at their membership cache interval.
func (s *Service) Run(ctx context.Context) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		s.RunDue(ctx)
		timer.Reset(s.tick)
	}
}

// defaultMaxPluginBuildsPerTick caps how many remote plugin-backed collections
// from any single add-on RunDue refreshes in one scheduler tick, so importing
// hundreds of add-on catalogues spreads refreshes naturally without bursting.
const defaultMaxPluginBuildsPerTick = 12

// pluginAddonID returns the owning plugin ID when a collection reads from a
// plugin list source ("plugin:<addonID>/<key>").
func pluginAddonID(sp core.CollectionSpec) string {
	for _, src := range sp.Sources {
		if rest, ok := strings.CutPrefix(src.Kind, "plugin:"); ok {
			if id, _, ok := strings.Cut(rest, "/"); ok && id != "" {
				return id
			}
		}
	}
	return ""
}

// RunDue rebuilds every collection that is due and returns how many were
// built.
func (s *Service) RunDue(ctx context.Context) int {
	return s.runDue(ctx, true, 0)
}

// RunDueRebuilds processes due builds outside the maintenance window. Keep
// builds serial and pause between attempts to spread out overdue work.
func (s *Service) RunDueRebuilds(ctx context.Context) int {
	return s.runDue(ctx, false, 250*time.Millisecond)
}

type pluginRefreshRetry struct {
	spec  string
	next  time.Time
	delay time.Duration
}

func (s *Service) pluginRefreshWaiting(row *specRow) bool {
	_, waiting := s.pluginRefreshRetry(row)
	return waiting
}

// pluginRefreshRetry is when a failed add-on refresh may run again, while it
// waits for that.
func (s *Service) pluginRefreshRetry(row *specRow) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	retry := s.pluginRetries[row.id]
	return retry.next, retry.spec == row.rawSpec && s.now().Before(retry.next)
}

func (s *Service) recordPluginRefresh(row *specRow, retryNeeded bool) (firstFailure bool) {
	maxDelay := max(s.tick, s.minimumSourceRefresh(row.spec))
	s.mu.Lock()
	defer s.mu.Unlock()
	if !retryNeeded {
		delete(s.pluginRetries, row.id)
		return false
	}
	if s.pluginRetries == nil {
		s.pluginRetries = make(map[int64]pluginRefreshRetry)
	}
	retry := s.pluginRetries[row.id]
	firstFailure = retry.spec != row.rawSpec || retry.delay == 0
	if firstFailure {
		retry = pluginRefreshRetry{spec: row.rawSpec, delay: s.tick}
	} else {
		retry.delay = min(retry.delay*2, maxDelay)
	}
	retry.next = s.now().Add(retry.delay)
	s.pluginRetries[row.id] = retry
	return firstFailure
}

// dueScan is when the refresh pass outside the maintenance window next has
// a collection to build. A pass that builds nothing records the earliest
// time one of the collections it read falls due; until then a pass reads
// only the rebuild queue, so an idle server does not read every collection
// every pass. A collection change (forgetRowMemo, invalidateMany, a remote
// hint) resets it.
type dueScan struct {
	next  time.Time
	known bool
	// generation counts resets, so a pass that read its collections before
	// a change does not record a schedule after it.
	generation uint64
}

// scanBuildKey marks a build the refresh pass runs itself (see runDue).
type scanBuildKey struct{}

func (d *dueScan) resetLocked() {
	d.next, d.known = time.Time{}, false
	d.generation++
}

func (s *Service) scanNotDue() (bool, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scan.known && s.now().Before(s.scan.next), s.scan.generation
}

func (s *Service) recordScan(generation uint64, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scan.generation == generation {
		s.scan.next, s.scan.known = next, true
	}
}

func (s *Service) runDue(ctx context.Context, maintenance bool, spacing time.Duration) int {
	if maintenance {
		s.repairMemberTiers(ctx)
		s.recordMembersPlain(ctx)
	}
	queued, err := s.queuedRebuilds(ctx)
	if err != nil {
		s.log.Warn("collections: read rebuild queue", "err", err)
	}
	notDue, scanGeneration := s.scanNotDue()
	if !maintenance && err == nil && len(queued) == 0 && notDue {
		return 0
	}
	rows, err := s.loadRows(ctx)
	if err != nil {
		s.log.Warn("collections: scheduler", "err", err)
		return 0
	}
	// next is the earliest time a collection read here falls due, while
	// nothing is due now (scheduled stays false).
	var next time.Time
	scheduled := false
	noteDue := func(at time.Time) {
		if !scheduled || at.Before(next) {
			next, scheduled = at, true
		}
	}
	dueNow := false
	indexInvalidated := false
	perAddonLimit := s.maxPluginBuildsPerTick
	if perAddonLimit <= 0 {
		perAddonLimit = defaultMaxPluginBuildsPerTick
	}
	addonBuilds := map[string]int{}
	built := 0
	attempted := false
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		if !row.builtin && row.owner > 0 && len(row.spec.Sources) == 1 && row.spec.Sources[0].Kind == "titles" && len(row.spec.Sources[0].Keys) == 0 {
			if maintenance {
				_ = s.deleteRow(ctx, row.id)
			}
			continue
		}
		forced := queued[row.id]
		if !forced && (row.seasonal() || !s.due(row)) {
			if at, ok := s.dueAt(row); ok && !row.seasonal() {
				noteDue(at)
			}
			continue
		}
		addonID := pluginAddonID(row.spec)
		if addonID != "" && addonBuilds[addonID] >= perAddonLimit {
			dueNow = true
			continue
		}
		if addonID != "" {
			if retry, waiting := s.pluginRefreshRetry(row); waiting {
				noteDue(retry)
				continue
			}
		}
		if attempted && spacing > 0 && !schedule.Wait(ctx, time.Now, spacing) {
			break
		}
		attempted = true
		if forced && !indexInvalidated {
			s.invalidateBuildIndex()
			indexInvalidated = true
		}
		// The pass's own build does not reset the scan it is recording.
		bctx, cancel := context.WithTimeout(context.WithValue(ctx, scanBuildKey{}, true), 5*time.Minute)
		if forced {
			bctx = context.WithValue(bctx, freshListContextKey{}, true)
		}
		ms, err := s.build(bctx, row)
		cancel()
		if addonID != "" {
			addonBuilds[addonID]++
		}
		if err != nil {
			dueNow = true // retried next pass
			if addonID == "" && ctx.Err() == nil {
				s.log.Warn("collections: refresh failed", "collection", row.spec.Name, "err", err)
			}
			continue
		}
		if forced {
			if _, err := s.db.ExecContext(ctx, `UPDATE collections_specs SET rebuild_queued=0 WHERE id=?`, row.id); err != nil {
				s.log.Warn("collections: clear queued rebuild", "id", row.publicID(), "err", err)
			}
		}
		if ms == nil {
			dueNow = true
		} else {
			rebuilt := *row
			rebuilt.lastBuilt, rebuilt.buildHash = s.now(), ms.hash
			rebuilt.partialBuild = ms.partialBuild
			if at, ok := s.dueAt(&rebuilt); ok {
				noteDue(at)
			}
		}
		built++
	}
	if !maintenance && !dueNow && ctx.Err() == nil {
		if !scheduled {
			// Nothing here is ever built on a schedule: only a change
			// (which resets the scan) can make one due.
			next = s.now().Add(100 * 365 * 24 * time.Hour)
		}
		s.recordScan(scanGeneration, next)
	}
	return built
}

func (s *Service) due(row *specRow) bool {
	last, interval, ok := s.refreshSchedule(row)
	return ok && schedule.Due(s.now(), last, interval)
}

func (s *Service) partialBuildDue(row *specRow) bool {
	return schedule.Due(s.now(), row.lastBuilt, s.tick)
}

// dueAt is when due(row) becomes true, for a row the schedule builds.
func (s *Service) dueAt(row *specRow) (time.Time, bool) {
	last, interval, ok := s.refreshSchedule(row)
	if !ok || last.IsZero() {
		return time.Time{}, ok
	}
	return last.Add(interval), true
}

// refreshSchedule is a row's last build and refresh interval; ok is false
// for a row the schedule never builds. A zero last means due now.
func (s *Service) refreshSchedule(row *specRow) (last time.Time, interval time.Duration, ok bool) {
	if _, dynamic := etherSource(row.spec); dynamic {
		return time.Time{}, 0, false
	}
	if _, ok := localFacetSpec(row.spec); ok {
		return time.Time{}, 0, false
	}
	if row.spec.AddonSync != nil && row.spec.AddonSync.Removed {
		return time.Time{}, 0, false
	}
	if row.lastBuilt.IsZero() || row.buildHash == "" {
		return time.Time{}, 0, true // includes live collections, so the Studio has a count
	}
	if row.partialBuild {
		return row.lastBuilt, s.tick, true
	}
	interval = refreshInterval(row.spec.Refresh)
	minimum := s.minimumSourceRefresh(row.spec)
	if row.spec.Refresh == RefreshLive && minimum == 0 {
		interval = s.liveTTL
	}
	if minimum > interval {
		interval = minimum
	}
	return row.lastBuilt, interval, true
}
