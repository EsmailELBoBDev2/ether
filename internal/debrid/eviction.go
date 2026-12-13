package debrid

import (
	"maps"

	"github.com/braedonsaunders/ether/internal/ramcache"
)

// BusyCacheReleases adds namespaces owned by open sources, including
// sources whose payload was replaced while they were still in use.
func (e *Engine) BusyCacheReleases(dst map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id := range e.openFiles {
		dst[id] = true
	}
}

// EvictIdleMemory serializes RAM eviction with source acquisition.
func (e *Engine) EvictIdleMemory(ids, protected map[string]bool) (int64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	busy := make(map[string]bool, len(protected)+len(e.openFiles))
	maps.Copy(busy, protected)
	for id := range e.openFiles {
		busy[id] = true
	}
	return e.memoryCache.Evict(ramcache.Debrid, ids, busy)
}
