package stream

import "github.com/braedonsaunders/ether/internal/ramcache"

func (e *Engine) linkReleaseLocked(rel *release, aliases []string) {
	for _, id := range aliases {
		if id == "" {
			continue
		}
		if _, ok := rel.aliases[id]; ok {
			continue
		}
		if rel.aliases == nil {
			rel.aliases = make(map[string]struct{})
		}
		rel.aliases[id] = struct{}{}
		e.hot.extended.LinkUsenet(id, rel.digest)
	}
}

func (e *Engine) putHot(rel *release, key segKey, seg *segData) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if rel.refs > 0 {
		e.hot.put(key, seg, rel.aliases)
	}
}

// BusyCacheReleases adds disk namespaces still owned by a source or an
// asynchronous publisher. A source's digest can have several namespaces.
func (e *Engine) BusyCacheReleases(dst map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, el := range e.releases {
		rel := el.Value.(*release)
		if rel.refs > 0 {
			for id := range rel.aliases {
				dst[id] = true
			}
		}
	}
	for id := range e.cacheWriters {
		dst[id] = true
	}
}

// DecodedEviction describes the engine hot buffer and shared Usenet RAM
// independently. Both layers use the NZB digest as their cache key.
type DecodedEviction struct {
	HotBytes, MemoryBytes       int64
	HotRetained, MemoryRetained bool
}

// EvictIdleDecoded flushes decoded bytes for one external release ID, or
// all releases for an empty ID. The same mutex serializes acquisition and
// eviction. Sources, fetches and repairs hold references until they finish
// publishing, including fetches whose original caller has left.
func (e *Engine) EvictIdleDecoded(id string, protected map[string]bool) DecodedEviction {
	e.mu.Lock()
	defer e.mu.Unlock()
	var targets map[string]bool
	if id != "" {
		targets = map[string]bool{}
		e.hot.extended.UsenetDigests(id, targets)
	}
	busy := map[string]bool{}
	for id := range protected {
		e.hot.extended.UsenetDigests(id, busy)
	}
	for digest, el := range e.releases {
		rel := el.Value.(*release)
		if _, matches := rel.aliases[id]; targets != nil && matches {
			targets[digest] = true
		}
		if rel.refs > 0 {
			busy[digest] = true
		}
		for alias := range rel.aliases {
			if protected[alias] {
				busy[digest] = true
				break
			}
		}
	}
	hot, hotRetained := e.hot.evict(targets, busy)
	memory, memoryRetained := e.hot.extended.Evict(ramcache.Usenet, targets, busy)
	return DecodedEviction{hot, memory, hotRetained, memoryRetained}
}
