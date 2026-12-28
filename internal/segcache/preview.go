package segcache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

const (
	previewPercent   = 2
	previewFilmLimit = 400 << 20
)

type previewKey struct {
	id  string
	tag [8]byte
}

type previewFilm struct {
	key    previewKey
	pieces lruList
	bytes  int64
}

func (c *Cache) previewExcessLocked() int64 {
	used := c.previewUsed.Load()
	if used == 0 {
		return 0
	}
	return used - scalePercent(c.usageLimitLocked(c.floorCapSnap, c.floorOKSnap), previewPercent)
}

// PreviewRoom checks the last measurement. It reserves no bytes.
func (c *Cache) PreviewRoom(id string, tag [8]byte, size int64) bool {
	if id == "" || c.shared != nil {
		return false
	}
	owner := c.ownerLocks.key(id)
	owner.RLock()
	defer owner.RUnlock()
	if c.blocked(id) {
		return false
	}
	_, gen, ok := c.tryProtected()
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _, _, err := c.checkPreviewRoomLocked(previewKey{id, tag}, size, gen, c.files)
	return err == nil
}

func (c *Cache) blocked(id string) bool {
	c.mu.Lock()
	check := c.blockCheck
	c.mu.Unlock()
	return check != nil && check(id)
}

func (c *Cache) previewFitsLocked(key previewKey, size int64) bool {
	if c.roomUnknownLocked() || size <= 0 || size > previewFilmLimit {
		return false
	}
	limit := c.usageLimitLocked(c.floorCapSnap, c.floorOKSnap)
	if size > scalePercent(limit, previewPercent) {
		return false
	}
	f := c.previews[key]
	return f == nil || size <= previewFilmLimit-f.bytes
}

// Count eligible bytes by release, without walking pieces or moving parked
// entries. Only a playing release can reclaim an idle release's share.
func (c *Cache) previewRoomLocked(key previewKey, size int64, prot map[string]bool) (need, idle int64, fits bool) {
	if !c.previewFitsLocked(key, size) {
		return 0, 0, false
	}
	limit := c.usageLimitLocked(c.floorCapSnap, c.floorOKSnap)
	files := int64(0)
	if c.files != nil {
		files = c.fileAccounted
	}
	total, err := sumSizes(c.used, c.segmentReserved, c.roomUnlinkBytes, files, size)
	if err != nil || total-limit > size {
		return 0, 0, false
	}
	need = max(0, total-limit)
	share := c.previewUsed.Load() + size - scalePercent(limit, previewPercent)
	if need == 0 && share <= 0 {
		return 0, 0, true
	}
	if _, live := c.pins[key.id][livePlaybackPin]; live {
		for k, f := range c.previews {
			if _, playing := c.pins[k.id][livePlaybackPin]; !playing && !c.previewPinnedLocked(k.id) {
				idle += f.bytes
				if idle >= max(share, need) {
					break
				}
			}
		}
	}
	if idle < share {
		return 0, 0, false
	}
	idle = min(idle, max(need, share))
	missing := need - idle
	if missing > 0 {
		for id, r := range c.rels {
			if !c.pinnedLocked(id) && !prot[id] {
				missing -= r.bytes - r.previewBytes
				if missing <= 0 {
					break
				}
			}
		}
	}
	return need, idle, missing <= 0
}

// tryProtected refreshes the snapshot outside the allocation lock. Read
// the latest set here, since the same callback may have returned a smaller
// set while we waited. Use that set for both counting and eviction.
func (c *Cache) checkPreviewRoomLocked(key previewKey, size int64, gen uint64, pool FilePool) (need, idle int64, prot map[string]bool, err error) {
	if snap := c.protSnap.Load(); snap != nil {
		prot = snap.set
	} else if c.hasProtFn.Load() {
		return 0, 0, nil, core.ErrPreviewBusy
	}
	if c.files != pool || gen != c.protGen.Load() {
		return 0, 0, nil, core.ErrPreviewBusy
	}
	need, idle, fits := c.previewRoomLocked(key, size, prot)
	if !fits {
		return 0, 0, nil, core.ErrPreviewFull
	}
	return need, idle, prot, nil
}

// PutPreviewParts writes the same bytes as PutParts. The segment lock hides the
// rename until admission checks the current pins and both byte limits.
func (c *Cache) PutPreviewParts(ctx context.Context, id string, seg int, tag [8]byte, head, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validKey(id, seg); err != nil {
		return err
	}
	key := previewKey{id, tag}
	size := int64(len(head)) + int64(len(data))
	c.mu.Lock()
	if r := c.rels[id]; r != nil {
		if r.segs[seg] != nil {
			c.mu.Unlock()
			return core.ErrPreviewTaken
		}
		if r.deleting[seg] > 0 {
			c.mu.Unlock()
			return core.ErrPreviewBusy
		}
	}
	if !c.previewFitsLocked(key, size) {
		c.mu.Unlock()
		return core.ErrPreviewFull
	}
	pool, floor := c.files, c.floorEnabled
	c.mu.Unlock()
	if pool != nil {
		if _, _, err := c.prepareFileRoom(size, false); err != nil {
			return err
		}
	} else if floor {
		if !c.evictMu.TryLock() {
			return core.ErrPreviewBusy
		}
		func() {
			defer c.evictMu.Unlock()
			c.floorCap(c.localUsed, true)
		}()
	}

	owner := c.ownerLocks.key(id)
	owner.RLock()
	blocked := c.blocked(id)
	owner.RUnlock()
	if blocked {
		return core.ErrPreviewFull
	}
	_, gen, ok := c.tryProtected()
	if !ok {
		return core.ErrPreviewBusy
	}
	c.mu.Lock()
	if _, _, _, err := c.checkPreviewRoomLocked(key, size, gen, pool); err != nil {
		c.mu.Unlock()
		return err
	}
	r := c.releaseLocked(id)
	r.users++
	metaOK := r.metaOK
	c.mu.Unlock()
	defer c.releaseUse(r)
	if !metaOK {
		if err := c.ensureReleaseDir(r, false); err != nil {
			return err
		}
	}
	tmp, err := c.writeTemp(r.dir, seg, head, data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)

	final := filepath.Join(r.dir, segName(seg))
	var pending pendingCacheEvents
	var victims []*entry
	var beforeUnlink func()
	var wake bool
	publish := func(accounted, unwritten int64, _ FileCandidates) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The pool may have waited for a sweep. Recheck the owner here
		// without holding up ordinary writers during that wait.
		owner := c.ownerLocks.key(id)
		if !owner.TryRLock() {
			return core.ErrPreviewBusy
		}
		defer owner.RUnlock()
		if c.blocked(id) {
			return core.ErrPreviewFull
		}
		st := c.segmentLock(id, seg)
		if !st.TryLock() {
			return errPreviewSegment
		}
		defer st.Unlock()
		if !c.evictMu.TryLock() {
			return core.ErrPreviewBusy
		}
		defer c.evictMu.Unlock()
		c.mu.Lock()
		if r.segs[seg] != nil {
			c.mu.Unlock()
			return core.ErrPreviewTaken
		}
		if r.deleting[seg] > 0 || c.files != pool || accounted < unwritten || unwritten < 0 {
			c.mu.Unlock()
			return core.ErrPreviewBusy
		}
		if pool != nil {
			c.fileAccounted = accounted
			c.publishRoomLocked()
		}
		_, _, _, err := c.checkPreviewRoomLocked(key, size, gen, pool)
		c.mu.Unlock()
		if err != nil {
			return err
		}
		if c.beforeRename != nil {
			c.beforeRename(id)
		}
		renaming := time.Now()
		err = os.Rename(tmp, final)
		c.noteDisk(diskRename, renaming)
		if err != nil {
			return err
		}

		c.mu.Lock()
		need, idle, prot, err := c.checkPreviewRoomLocked(key, size, gen, pool)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			c.mu.Unlock()
			if removeErr := os.Remove(final); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				// The file survived. Charge it once just as discovery would.
				c.mu.Lock()
				if !c.closed {
					now := c.now().UnixNano()
					c.insertLocked(r, seg, size, now)
					c.checkBudgetTransitionLocked(&pending)
					wake = c.shouldWakeEvictLocked(now)
				}
				c.mu.Unlock()
				return removeErr
			}
			return err
		}
		before := c.used
		victims = c.dropPreviewsLocked(idle, false, nil)
		if c.used > before-need {
			victims = c.dropOrdinaryLocked(before-need, -1, time.Time{}, prot, victims)
			if c.used > before-need {
				// A concurrent pass can have parked eligible pieces using
				// an older protection set. Count them as the room check did.
				c.unparkLocked()
				victims = c.dropOrdinaryLocked(before-need, -1, time.Time{}, prot, victims)
			}
		}
		beforeUnlink = c.beforeUnlink
		c.recordEvictionLocked(before-c.used, len(victims), &pending)
		e := c.indexEntryLocked(r, seg, size, c.now().UnixNano())
		c.markPreviewLocked(e, key)
		c.checkBudgetTransitionLocked(&pending)
		c.mu.Unlock()
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, gen, ok = c.tryProtected()
		if !ok {
			return core.ErrPreviewBusy
		}
		if pool != nil {
			err = pool.WithAllocation(ctx, publish)
		} else {
			err = publish(0, 0, nil)
		}
		if !errors.Is(err, errPreviewSegment) {
			break
		}
		// Never hold the allocation or eviction lock while waiting on IO.
		st := c.segmentLock(id, seg)
		for !st.TryLock() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
			st = c.segmentLock(id, seg)
		}
		st.Unlock()
	}
	if wake {
		c.signalEvict()
	}
	if len(victims) > 0 {
		if beforeUnlink != nil {
			beforeUnlink()
		}
		if unlinkErr := c.deleteFiles(victims, false); unlinkErr != nil {
			c.logger.Warn("evict segments", "err", unlinkErr)
		}
	}
	c.publishPendingEvents(pending)
	return err
}

var errPreviewSegment = errors.New("preview segment in use")

func (c *Cache) markPreviewLocked(e *entry, key previewKey) {
	if c.previews == nil {
		c.previews = make(map[previewKey]*previewFilm)
	}
	f := c.previews[key]
	if f == nil {
		f = &previewFilm{key: key}
		c.previews[key] = f
	}
	if e.rel.previews == nil {
		e.rel.previews = make(map[int]*previewFilm)
	}
	e.rel.previews[e.seg] = f
	e.preview = true
	f.pieces.pushFront(e)
	f.bytes += e.size
	e.rel.previewBytes += e.size
	c.previewUsed.Add(e.size)
}

func (c *Cache) unmarkPreviewLocked(e *entry) {
	r := e.rel
	f := r.previews[e.seg]
	f.pieces.remove(e)
	f.bytes -= e.size
	r.previewBytes -= e.size
	c.previewUsed.Add(-e.size)
	e.preview = false
	delete(r.previews, e.seg)
	if r.previewBytes == 0 {
		r.previews = nil
	}
	if f.bytes == 0 {
		delete(c.previews, f.key)
	}
}

// PromotePreview records successful playback of the matching file.
func (c *Cache) PromotePreview(id string, seg int, tag [8]byte) bool {
	if c.previewUsed.Load() == 0 {
		return false
	}
	st := c.segmentLock(id, seg)
	st.RLock()
	defer st.RUnlock()
	c.mu.Lock()
	r := c.rels[id]
	if c.closed || r == nil || r.previews[seg] == nil || r.previews[seg].key.tag != tag {
		c.mu.Unlock()
		return false
	}
	e := r.segs[seg]
	now := c.now()
	c.unmarkPreviewLocked(e)
	c.useEntryLocked(e, now.UnixNano())
	e.touched = now.UnixNano()
	c.mu.Unlock()
	path := filepath.Join(r.dir, segName(seg))
	if err := os.Chtimes(path, now, now); err != nil && !errors.Is(err, os.ErrNotExist) {
		c.logger.Debug("touch segment", "path", path, "err", err)
	}
	return true
}

func (c *Cache) previewPinnedLocked(id string) bool {
	for reason := range c.pins[id] {
		if !transient(reason) {
			return true
		}
	}
	return false
}

// Within a film, later fetches usually lie farther ahead.
func (c *Cache) dropPreviewsLocked(need int64, playing bool, victims []*entry) []*entry {
	if need <= 0 || c.previewUsed.Load() == 0 {
		return victims
	}
	for key, f := range c.previews {
		_, live := c.pins[key.id][livePlaybackPin]
		if live != playing || c.previewPinnedLocked(key.id) {
			continue
		}
		for f.pieces.head != nil {
			e := f.pieces.head
			need -= e.size
			c.metrics.EvictedBytes += e.size
			c.dropLocked(e)
			victims = append(victims, e)
			if need <= 0 {
				return victims
			}
		}
	}
	return victims
}
