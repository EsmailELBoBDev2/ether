package webdav

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/lru"
)

type directoryKey struct {
	viewer       int64
	device, kind string
	parent       frontend.RatingKey
	fresh        frontend.PageFreshness
}

type directoryIndex struct {
	entries []resource
	byName  map[string]resource
}

type directoryBuild struct {
	done  chan struct{}
	index *directoryIndex
	err   error
}

type directoryCache struct {
	ctx      context.Context
	cancel   context.CancelFunc
	work     sync.WaitGroup
	mu       sync.Mutex
	ready    *lru.Cache[directoryKey, *directoryIndex]
	building map[directoryKey]*directoryBuild
}

func (i *instance) directoryKey(viewer *frontend.Viewer, device frontend.Device, node resource) directoryKey {
	key := directoryKey{viewer: viewer.ID, device: device.ID, kind: node.kind, parent: node.key}
	if i.host.PageFreshness != nil {
		f := i.host.PageFreshness()
		key.fresh = frontend.PageFreshness{
			Catalog: f.Catalog, Config: f.Config, Hidden: f.Hidden, Grants: f.Grants, Accounts: f.Accounts,
			Safety: f.Safety, Libraries: f.Libraries, KindSync: f.KindSync, Availability: f.Availability, EpisodeOrder: f.EpisodeOrder,
		}
	} else {
		key.fresh.Catalog = uint64(time.Now().Unix() / 30)
	}
	return key
}

func (i *instance) buildDirectory(r *http.Request, viewer *frontend.Viewer, device frontend.Device, node resource) (*directoryIndex, error) {
	entries, err := i.listChildren(r, viewer, device, node)
	if err != nil {
		return nil, err
	}
	index := &directoryIndex{entries: entries, byName: make(map[string]resource, len(entries))}
	for _, child := range entries {
		// Preserve the first match from the sorted directory listing.
		if _, exists := index.byName[child.name]; !exists {
			index.byName[child.name] = child
		}
	}
	return index, nil
}

// A cold directory joins one background build. Once published, even a
// missing path component is a map lookup. Never serve a prior policy stamp.
func (i *instance) directory(r *http.Request, viewer *frontend.Viewer, device frontend.Device, node resource) (*directoryIndex, error) {
	if node.kind == "root" || node.kind == "movie" {
		return i.buildDirectory(r, viewer, device, node)
	}
	c := &i.directories
	for {
		key := i.directoryKey(viewer, device, node)
		c.mu.Lock()
		if c.ctx.Err() != nil {
			c.mu.Unlock()
			return nil, c.ctx.Err()
		}
		if c.ready == nil {
			c.ready = lru.New(lru.Options[directoryKey, *directoryIndex]{MaxEntries: 512, MaxCost: 400000, Cost: func(_ directoryKey, d *directoryIndex) int64 {
				return int64(len(d.entries))
			}})
			c.building = make(map[directoryKey]*directoryBuild)
		}
		if index, ok := c.ready.Get(key); ok {
			c.mu.Unlock()
			return index, nil
		}
		build := c.building[key]
		if build == nil {
			if len(c.building) >= 4 {
				c.mu.Unlock()
				return nil, frontend.ErrNotAvailable
			}
			build = &directoryBuild{done: make(chan struct{})}
			c.building[key] = build
			c.work.Add(1)
			go func() {
				defer c.work.Done()
				ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
				defer cancel()
				build.index, build.err = i.buildDirectory(r.WithContext(ctx), viewer, device, node)
				current := key == i.directoryKey(viewer, device, node)
				c.mu.Lock()
				if build.err == nil && current {
					c.ready.Add(key, build.index)
				}
				delete(c.building, key)
				close(build.done)
				c.mu.Unlock()
			}()
		}
		c.mu.Unlock()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-build.done:
			if key == i.directoryKey(viewer, device, node) {
				return build.index, build.err
			}
		}
	}
}
