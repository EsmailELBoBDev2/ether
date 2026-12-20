package stream

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"sync"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lru"
)

// The disk cache keeps a release's articles under that release's ID, and an
// ID names one indexer's listing. Two indexers listing the same posting give
// two IDs for the same articles, so a second viewer of the "same" release
// could miss every article the first viewer stored and fetch it again.
//
// A posted file's identity is its article list. Every source registers, per
// file, the cache namespace and slot base it reads and writes under (a file
// home). Before a fetch, a miss in the reader's own namespace tries the other
// homes of the same file, so each article is fetched from providers once
// while any listing of it is cached. Nothing is copied: the bytes stay where
// they were written, and every hit is checked against the reader's own slot
// exactly like an ordinary cache hit.

const (
	// maxFileHomes bounds the files remembered (a release has one to a few
	// hundred; an entry is about 150 bytes). Files opened or read recently
	// stay; an evicted file only loses cross-listing hits.
	maxFileHomes = 16384
	// maxHomesPerFile bounds the listings tried per miss.
	maxHomesPerFile = 4
)

type fileIdentity [sha256.Size]byte

type fileHome struct {
	cacheID string
	segBase int
}

type fileHomes struct {
	mu    sync.Mutex
	homes *lru.Cache[fileIdentity, []fileHome]
}

func newFileHomes() *fileHomes {
	return &fileHomes{homes: lru.New(lru.Options[fileIdentity, []fileHome]{MaxEntries: maxFileHomes})}
}

// identity hashes the file's listed message-IDs in part order. It is
// computed once: the listing never changes after the release is parsed.
func (pf *postedFile) identity() (fileIdentity, bool) {
	pf.identOnce.Do(func() {
		listed := pf.file.SegmentCount()
		if listed <= 0 {
			return
		}
		h := sha256.New()
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(listed))
		h.Write(n[:])
		pf.mu.RLock()
		for i := range listed {
			if i < len(pf.slots) {
				h.Write([]byte(pf.slots[i].msgID))
			}
			h.Write([]byte{0})
		}
		pf.mu.RUnlock()
		h.Sum(pf.ident[:0])
		pf.identOK = true
	})
	return pf.ident, pf.identOK
}

// register records that cacheID holds rel's files at their slot bases.
func (h *fileHomes) register(rel *release, cacheID string) {
	if h == nil || cacheID == "" {
		return
	}
	for _, pf := range rel.files {
		if pf == nil {
			continue
		}
		id, ok := pf.identity()
		if !ok {
			continue
		}
		home := fileHome{cacheID: cacheID, segBase: pf.segBase}
		h.mu.Lock()
		list, _ := h.homes.Get(id)
		next := make([]fileHome, 0, min(len(list)+1, maxHomesPerFile))
		next = append(next, home)
		for _, other := range list {
			if other != home && len(next) < maxHomesPerFile {
				next = append(next, other)
			}
		}
		h.homes.Add(id, next)
		h.mu.Unlock()
	}
}

// others returns the homes of pf other than (cacheID, pf.segBase).
func (h *fileHomes) others(pf *postedFile, cacheID string) []fileHome {
	if h == nil {
		return nil
	}
	id, ok := pf.identity()
	if !ok {
		return nil
	}
	h.mu.Lock()
	list, _ := h.homes.Get(id) // a file being read stays remembered
	h.mu.Unlock()
	out := make([]fileHome, 0, len(list))
	for _, home := range list {
		if home.cacheID != cacheID || home.segBase != pf.segBase {
			out = append(out, home)
		}
	}
	return out
}

// sharedFileSegment reads listed slot i of pf from another listing's cache
// namespace. A hit passes the same identity check as an ordinary cache hit;
// repaired spans and span references stay with their own listing.
func (e *Engine) sharedFileSegment(ctx context.Context, cacheID string, pf *postedFile, i int) (*segData, bool) {
	if e.cache == nil || i < 0 || i >= pf.file.SegmentCount() {
		return nil, false
	}
	homes := e.homes.others(pf, cacheID)
	if len(homes) == 0 {
		return nil, false
	}
	hc, _ := e.cache.(hasCache)
	for _, home := range homes {
		slot := home.segBase + i
		if hc != nil && !hc.Has(home.cacheID, slot) {
			continue
		}
		b, ok := core.GetCachedSegment(ctx, e.cache, home.cacheID, slot)
		if !ok {
			continue
		}
		seg, ok := decodeSegment(b)
		if !ok || seg.repairedSpan || !pf.acceptCachedSegment(i, seg) {
			continue
		}
		e.sharedHits.Add(1)
		return seg, true
	}
	return nil, false
}
