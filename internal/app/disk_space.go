package app

import (
	"context"
	"path/filepath"

	"github.com/braedonsaunders/ether/internal/datafs"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/problems"
	"github.com/braedonsaunders/ether/internal/segcache"
)

type cacheDiskSpace struct {
	reclaimable, protected int64
}

func (s cacheDiskSpace) afterEviction(total, free int64) int64 {
	return free + min(s.reclaimable, total-free)
}

func (s cacheDiskSpace) withoutCache(total, free int64) int64 {
	available := s.afterEviction(total, free)
	return available + min(s.protected, total-available)
}

func (s cacheDiskSpace) blocksReserve(total, free int64) bool {
	reserve := segcache.MinFreeBytes(total)
	return s.afterEviction(total, free) < reserve && s.withoutCache(total, free) >= reserve
}

func (a *App) checkDiskSpace() {
	if a == nil || a.eventBus == nil {
		return
	}
	h := a.ensureSystemEvents()
	if h.diskFunc == nil {
		return
	}
	dataPath := a.opts.DataDir
	var data, local, remote cacheDiskSpace
	var cachePath string
	var nasDisk segcache.DiskUsageFunc
	var budgetBlocked bool
	localKnown, remoteKnown := true, true
	if a.cache != nil {
		cachePath = a.cache.Directory()
		nasDisk = a.cache.NASDiskUsage()
		segments, segmentErr := a.cache.SegmentDiskSpace(false)
		var retained, protected int64
		var fileErr error
		if a.mediaFiles != nil && a.cache.HasDiskBackend() {
			retained, protected, fileErr = a.mediaFiles.DiskSpace()
		}
		localKnown = segmentErr == nil && fileErr == nil
		local.protected = segments.Protected + protected
		local.reclaimable = max(segments.Retained-segments.Protected, 0) + max(retained-protected, 0)
		if nasDisk != nil {
			shared, err := a.cache.SegmentDiskSpace(true)
			remoteKnown = err == nil
			remote = cacheDiskSpace{reclaimable: max(shared.Retained-shared.Protected, 0), protected: shared.Protected}
			budgetBlocked = remoteKnown && localKnown && shared.Budget > 0 && shared.Protected+protected > shared.Budget
		}
		budgetBlocked = budgetBlocked || (localKnown && segments.Budget > 0 && local.protected > segments.Budget)
	}

	onDataVolume := cachePath != "" && dataPath != "" && datafs.SameVolume(cachePath, dataPath)
	if onDataVolume {
		data = local
	}
	if a.overlays != nil && dataPath != "" && datafs.SameVolume(filepath.Join(a.localCacheRoot(), "overlays"), dataPath) {
		bytes, _ := a.overlays.DiskUsage()
		data.reclaimable += bytes
	}

	cacheBlocked := budgetBlocked
	cacheKnown := localKnown && remoteKnown
	blockedPath := cachePath
	var blockedTotal, blockedFree int64
	checkCache := func(path string, total, free int64, s cacheDiskSpace, budgetBlocked bool) {
		if s.blocksReserve(total, free) || budgetBlocked {
			cacheBlocked = true
			blockedPath, blockedTotal, blockedFree = path, total, s.afterEviction(total, free)
		}
	}
	if dataPath != "" {
		total, free, err := h.diskFunc(dataPath)
		if err == nil && total > 0 {
			free = min(max(free, 0), total)
			if !onDataVolume || localKnown {
				a.evaluateDiskVolume("data", dataPath, total, data.withoutCache(total, free))
			}
			if onDataVolume && localKnown {
				checkCache(cachePath, total, free, data, budgetBlocked)
			}
		} else if onDataVolume {
			cacheKnown = false
		}
	}
	if cachePath != "" && !onDataVolume && localKnown {
		total, free, err := h.diskFunc(cachePath)
		if err == nil && total > 0 {
			checkCache(cachePath, total, min(max(free, 0), total), local, budgetBlocked)
		} else {
			cacheKnown = false
		}
	}
	if nasDisk != nil && remoteKnown {
		total, free, err := nasDisk()
		if err == nil && total > 0 {
			checkCache("NAS", total, min(max(free, 0), total), remote, budgetBlocked)
		} else {
			cacheKnown = false
		}
	}
	if cacheBlocked && blockedTotal > 0 {
		a.setDiskProblem("cache", blockedPath, blockedTotal, blockedFree, true)
	} else if cacheKnown && !cacheBlocked {
		a.setDiskProblem("cache", cachePath, 0, 0, false)
	}
}

func (a *App) evaluateDiskVolume(volume, path string, total, free int64) {
	if total <= 0 {
		return
	}
	free = min(max(free, 0), total)
	a.setDiskProblem(volume, path, total, free, free < segcache.MinFreeBytes(total))
}

func (a *App) setDiskProblem(volume, path string, total, free int64, low bool) {
	if a == nil || a.eventBus == nil {
		return
	}
	h := a.ensureSystemEvents()
	h.diskMu.Lock()
	wasLow := h.diskLow[volume]
	h.diskLow[volume] = low
	h.diskMu.Unlock()

	component := "disk:" + volume
	svc := a.problemsService()
	if svc != nil {
		svc.Recover(context.Background(), problems.TypeHealth, component, "")
	}
	if low {
		if !wasLow {
			a.publishEvent(events.EventSystemDiskLow, events.SystemDiskLowPayload{
				Volume: volume, Path: path, FreeBytes: free, TotalBytes: total,
				CacheBlocked: volume == "cache",
				PercentUsed:  float64(total-free) / float64(total) * 100,
			}, events.WithSource("disk"))
			a.observeSystemHealth(component, "degraded", "available disk space below threshold")
		}
		return
	}
	if wasLow {
		a.observeSystemHealth(component, "ok", "disk space recovered")
	}
	// Recover also on the first healthy sample after an upgrade or restart.
	// The in-memory edge tracker cannot know about an existing Problems row.
	if svc != nil {
		svc.Recover(context.Background(), problems.TypeDiskLow, volume, "")
	}
}
