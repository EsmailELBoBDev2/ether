package segcache

import (
	"context"
	"os"
	"path/filepath"
)

// PeekRetained is a read-only segment check for playback admission.
func (c *Cache) PeekRetained(ctx context.Context, id string, segment, prefixBytes int) ([]byte, int64, bool) {
	if ctx.Err() != nil || prefixBytes < 0 || validKey(id, segment) != nil {
		return nil, 0, false
	}
	if c.shared != nil {
		if fallback := c.shared.localFallback(); fallback != nil {
			return fallback.PeekRetained(ctx, id, segment, prefixBytes)
		}
		return c.shared.peekContext(ctx, id, segment, prefixBytes, false)
	}
	st := c.stripe(id, segment)
	st.RLock()
	defer st.RUnlock()
	c.mu.Lock()
	unavailable := c.closed || c.passThrough
	c.mu.Unlock()
	if unavailable {
		return nil, 0, false
	}
	dir := filepath.Join(c.dataDir, releaseDirRel(id))
	if stored, err := readReleaseMeta(dir); err != nil || stored != id {
		return nil, 0, false
	}
	path := filepath.Join(dir, segName(segment))
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < headerSize {
		return nil, 0, false
	}
	size := info.Size() - headerSize
	prefix, err := peekSegment(path, size, prefixBytes)
	return prefix, size, err == nil && ctx.Err() == nil
}
