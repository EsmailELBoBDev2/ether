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

func (s cacheDiskSpace) available(total, free int64) int64 {
	return free + min(s.reclaimable, total-free)
}

func (a *App) checkDiskSpace() {
	if a == nil || a.eventBus == nil {
		return
	}
	h := a.ensureSystemEvents()
	if h.diskFunc == nil {
		return
	}
	type volume struct {
		id, path string
		usage    segcache.DiskUsageFunc
		space    cacheDiskSpace
		unknown  bool
		remote   bool
	}
	var volumes []*volume
	addLocal := func(id, path string) *volume {
		for _, v := range volumes {
			if !v.remote && (v.path == path || datafs.SameVolume(v.path, path)) {
				return v
			}
		}
		v := &volume{id: id, path: path, usage: func() (int64, int64, error) { return h.diskFunc(path) }}
		volumes = append(volumes, v)
		return v
	}
	if a.opts.DataDir != "" {
		addLocal("data", a.opts.DataDir)
	}
	if a.cache != nil {
		path := a.cache.Directory()
		v := addLocal("cache", path)
		segments, err := a.cache.SegmentDiskSpace(false)
		v.space = cacheDiskSpace{max(segments.Retained-segments.Protected, 0), segments.Protected}
		v.unknown = err != nil
		if a.mediaFiles != nil && a.cache.HasDiskBackend() {
			files := addLocal("cache-files", filepath.Join(path, "plugin-media"))
			retained, protected, err := a.mediaFiles.DiskSpace()
			files.space.reclaimable += max(retained-protected, 0)
			files.space.protected += protected
			files.unknown = files.unknown || err != nil
		}
		if nasDisk := a.cache.NASDiskUsage(); nasDisk != nil {
			segments, err := a.cache.SegmentDiskSpace(true)
			volumes = append(volumes, &volume{
				id: "cache-nas", path: "NAS", usage: nasDisk, unknown: err != nil, remote: true,
				space: cacheDiskSpace{max(segments.Retained-segments.Protected, 0), segments.Protected},
			})
		}
	}
	if a.overlays != nil {
		if bytes, _ := a.overlays.DiskUsage(); bytes > 0 {
			v := addLocal("cache-posters", filepath.Join(a.localCacheRoot(), "overlays"))
			v.space.reclaimable += bytes
		}
	}
	checked := make(map[string]bool, len(volumes))
	for _, v := range volumes {
		checked[v.id] = true
		if !v.unknown {
			if total, free, err := v.usage(); err == nil && total > 0 {
				a.evaluateDiskSpace(v.id, v.path, total, free, v.space)
				continue
			}
		}
		a.setDiskProblem(v.id, v.path, 0, 0, false, false)
	}
	for _, id := range []string{"data", "cache", "cache-files", "cache-nas", "cache-posters"} {
		if !checked[id] {
			a.setDiskProblem(id, "", 0, 0, false, false)
		}
	}
}

func (a *App) evaluateDiskVolume(volume, path string, total, free int64) {
	a.evaluateDiskSpace(volume, path, total, free, cacheDiskSpace{})
}

func (a *App) evaluateDiskSpace(volume, path string, total, free int64, space cacheDiskSpace) {
	if total <= 0 {
		return
	}
	available := space.available(total, min(max(free, 0), total))
	floor := segcache.MinFreeBytes(total)
	// Attribute pressure to protected cache when freeing that space would
	// restore the reserve. A data-volume warning stays open in either case.
	protected := space.protected > 0 && space.protected >= floor-available
	switch {
	case available < floor:
		a.setDiskProblem(volume, path, total, available, true, protected)
	case available >= floor+min(256<<20, floor/4):
		a.setDiskProblem(volume, path, total, available, false, false)
	}
}

func (a *App) setDiskProblem(volume, path string, total, free int64, low, protected bool) {
	if a == nil || a.eventBus == nil {
		return
	}
	h := a.ensureSystemEvents()
	h.diskMu.Lock()
	wasLow := h.diskLow[volume]
	wasProtected := h.diskProtected[volume]
	h.diskLow[volume] = low
	h.diskProtected[volume] = protected
	h.diskMu.Unlock()

	component := "disk:" + volume
	svc := a.problemsService()
	if svc != nil {
		svc.Recover(context.Background(), problems.TypeHealth, component, "")
	}
	if low {
		if !wasLow || protected != wasProtected {
			a.publishEvent(events.EventSystemDiskLow, events.SystemDiskLowPayload{
				Volume: volume, Path: path, FreeBytes: free, TotalBytes: total,
				CacheBlocked: protected,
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
