package segcache

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

func previews(c *Cache) core.SegmentPreviewCache { return c }

func previewCacheT(t *testing.T, pooled bool, budget int64) *Cache {
	t.Helper()
	c := openT(t, t.TempDir(), budget)
	if pooled {
		c.SetFilePool(&fixedFilePool{})
	}
	if err := c.Account(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkInvariants(t, c) })
	return c
}

func putPicture(t *testing.T, c *Cache, id string, seg int, tag byte) {
	t.Helper()
	head := [8]byte{tag}
	if err := previews(c).PutPreviewParts(t.Context(), id, seg, head, head[:], []byte{1, 2}); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewLimits(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	p := previews(c)
	tag := [8]byte{1}
	if !p.PreviewRoom("a", tag, 20) || p.PreviewRoom("a", tag, 21) || p.PreviewRoom("a", tag, 0) || p.PreviewRoom("", tag, 1) {
		t.Fatal("wrong share")
	}
	putPicture(t, c, "a", 0, 1)
	if !p.PreviewRoom("b", tag, 10) || p.PreviewRoom("b", tag, 11) {
		t.Fatal("head or another release not counted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.PutPreviewParts(ctx, "a", 1, tag, nil, []byte{1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write: %v", err)
	}
	putPicture(t, c, "b", 1, 1)
	if err := p.PutPreviewParts(t.Context(), "b", 2, tag, nil, []byte{1}); !errors.Is(err, core.ErrPreviewFull) || c.Has("b", 2) || !c.Has("b", 1) || !c.Has("a", 0) {
		t.Fatalf("full share: %v", err)
	}
	c.SetBudget(32 << 30)
	const film = 400 << 20
	if !p.PreviewRoom("a", tag, film-10) || p.PreviewRoom("a", tag, film-9) || !p.PreviewRoom("a", [8]byte{2}, film) || p.PreviewRoom("a", [8]byte{2}, film+1) {
		t.Fatal("film limit must follow both release and tag")
	}
	if !previews(previewCacheT(t, false, 1000)).PreviewRoom("a", tag, 20) {
		t.Fatal("another cache lost room")
	}
}

func TestPreviewPlaybackReadPromotesPiece(t *testing.T) {
	c := previewCacheT(t, true, 1000)
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	mustPut(t, c, "a", 0, []byte{1})
	old := now.UnixNano()
	now = now.Add(time.Hour)
	putPicture(t, c, "a", 1, 1)
	putPicture(t, c, "a", 2, 1)
	path := segPath(c, "a", 1)
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	written := now
	now = now.Add(time.Hour)
	data, ok := c.GetContext(t.Context(), "a", 1)
	if !ok || len(data) != 10 || data[9] != 2 {
		t.Fatal("missing payload")
	}
	if _, size, ok := c.Peek("a", 1, 8); !ok || size != 10 || !c.Has("a", 1) {
		t.Fatal("missing prefix")
	}
	info, err := os.Stat(path)
	if err != nil || !info.ModTime().Equal(written) {
		t.Fatalf("read touched the file: %v %v", info, err)
	}
	c.mu.Lock()
	r := c.rels["a"]
	unchanged := r.lastUsed == old && r.head == r.tail && r.head.seg == 0 && c.lru.n == 1
	c.mu.Unlock()
	if !unchanged {
		t.Fatal("preview changed ordinary recency")
	}
	p := previews(c)
	tag := [8]byte{1}
	if [8]byte(data) != tag {
		t.Fatal("wrong file tag")
	}
	if p.PromotePreview("a", 1, [8]byte{2}) || p.PreviewRoom("a", tag, 1) {
		t.Fatal("read or wrong tag promoted a piece")
	}
	if !p.PromotePreview("a", 1, tag) || p.PromotePreview("a", 1, tag) || !p.PreviewRoom("a", tag, 10) || p.PreviewRoom("a", tag, 11) {
		t.Fatal("promotion did not give back exactly ten bytes once")
	}
	c.mu.Lock()
	recent := r.lastUsed == now.UnixNano() && r.head.seg == 1 && c.lru.head == r.head
	c.mu.Unlock()
	info, err = os.Stat(path)
	if err != nil || !info.ModTime().Equal(now) {
		t.Fatalf("promotion left stale time: %v %v", info, err)
	}
	if !recent {
		t.Fatal("promotion did not update recency")
	}
	mustPut(t, c, "a", 2, []byte{3})
	if p.PromotePreview("a", 2, tag) || !p.PreviewRoom("a", tag, 20) || c.ReleaseBytes("a") != 12 {
		t.Fatal("ordinary replacement miscounted")
	}
}

func TestPreviewRestart(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	putPicture(t, c, "a", 1, 1)
	putPicture(t, c, "a", 2, 1)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	next := openT(t, c.dir, 1000)
	if !next.Has("a", 1) {
		t.Fatal("lazy miss")
	}
	if err := next.Account(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := previews(next)
	if next.ReleaseBytes("a") != 20 || !p.PreviewRoom("a", [8]byte{}, 20) || p.PromotePreview("a", 1, [8]byte{1}) || p.PromotePreview("a", 2, [8]byte{1}) {
		t.Fatal("marks survived or bytes counted twice")
	}
	checkInvariants(t, next)
}

func TestPreviewPressure(t *testing.T) {
	for _, tc := range []struct {
		name             string
		pooled, adaptive bool
	}{
		{"local", false, false}, {"pool", true, false}, {"adaptive", false, true}, {"adaptive pool", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := previewCacheT(t, tc.pooled, 2000)
			if tc.adaptive {
				c.SetPolicy(Policy{Mode: "adaptive", ReplayBoost: time.Hour})
			}
			mustPut(t, c, "old", 0, make([]byte, 4))
			mustPut(t, c, "old", 1, make([]byte, 6))
			mustPut(t, c, "protected", 0, make([]byte, 980))
			c.Protect(func() map[string]bool { return map[string]bool{"protected": true} })
			for _, id := range []string{"playing", "new"} {
				if err := c.Pin(id, livePlaybackPin); err != nil {
					t.Fatal(err)
				}
			}
			putPicture(t, c, "playing", 0, 1)
			c.SetBudget(1000)
			p := previews(c)
			if !p.PreviewRoom("new", [8]byte{2}, 10) {
				t.Fatal("refused replaceable bytes")
			}
			req := c.evictReq.Load()
			putPicture(t, c, "new", 0, 2)
			c.waitEvict()
			if c.ReleaseBytes("old") != 0 || c.ReleaseBytes("protected") != 980 || !c.Has("playing", 0) || !c.Has("new", 0) || c.evictReq.Load() != req {
				t.Fatal("preview started a sweep or displaced the wrong bytes")
			}
			if !p.PromotePreview("new", 0, [8]byte{2}) {
				t.Fatal("lost preview")
			}
			if err := c.Pin("new", "owner"); err != nil {
				t.Fatal(err)
			}
			if p.PreviewRoom("next", [8]byte{}, 10) || !errors.Is(p.PutPreviewParts(t.Context(), "next", 0, [8]byte{}, nil, make([]byte, 10)), core.ErrPreviewFull) || !c.Has("playing", 0) {
				t.Fatal("no ordinary victim")
			}
		})
	}
}

func TestPreviewTrim(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pooled, floor bool
	}{
		{"budget", false, false}, {"pool budget", true, false}, {"floor", false, true}, {"pool floor", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := previewCacheT(t, tc.pooled, 2000)
			mustPut(t, c, "a", 0, make([]byte, 10))
			for id, reason := range map[string]string{"a": livePlaybackPin, "b": "playback:inprogress"} {
				if err := c.Pin(id, reason); err != nil {
					t.Fatal(err)
				}
			}
			c.Protect(func() map[string]bool { return map[string]bool{"a": true} })
			putPicture(t, c, "b", 1, 2)
			putPicture(t, c, "a", 1, 1)
			putPicture(t, c, "a", 2, 1)
			space, err := c.SegmentDiskSpace(false)
			if err != nil || space.Protected != 10 || space.Retained != 40 {
				t.Errorf("space %+v: %v", space, err)
			}
			if tc.floor {
				c.SetDiskUsage(func() (int64, int64, error) { return 2000, 1060, nil })
			} else {
				c.SetBudget(1000)
			}
			if c.Has("b", 1) || !c.Has("a", 2) {
				t.Fatal("idle film must go first")
			}
			c.SetBudget(500)
			if !c.Has("a", 0) || !c.Has("a", 1) || c.Has("a", 2) {
				t.Fatal("newest unused piece must go next")
			}
		})
	}
}

func TestPreviewPins(t *testing.T) {
	for _, reason := range []string{"owner", "shelf:1"} {
		t.Run(reason, func(t *testing.T) {
			c := previewCacheT(t, false, 1000)
			putPicture(t, c, "a", 0, 1)
			if err := c.Pin("a", reason); err != nil {
				t.Fatal(err)
			}
			if err := c.Pin("a", livePlaybackPin); err != nil {
				t.Fatal(err)
			}
			c.SetBudget(400)
			space, err := c.SegmentDiskSpace(false)
			if err != nil || space.Protected != 10 || !c.Has("a", 0) || previews(c).PreviewRoom("a", [8]byte{}, 1) {
				t.Fatal("retention pin ignored")
			}
			if err := c.Unpin("a", reason); err != nil || c.Has("a", 0) {
				t.Fatalf("left over share: %v", err)
			}
		})
	}
}

func TestPreviewFullCacheEvictsMarkedPiecesFirst(t *testing.T) {
	for _, mode := range []string{"segments", "whole file"} {
		t.Run(mode, func(t *testing.T) {
			c := previewCacheT(t, false, 2000)
			mustPut(t, c, "ordinary", 0, make([]byte, 10))
			if mode == "segments" {
				mustPut(t, c, "ordinary", 1, make([]byte, 970))
			} else {
				c.SetFilePool(&fixedFilePool{accounted: 970})
			}
			putPicture(t, c, "a", 1, 1)
			putPicture(t, c, "b", 1, 2)
			c.SetBudget(1000)
			if used, budget := c.Usage(); used != budget || used != 1000 {
				t.Fatalf("expected a full cache, got %d/%d", used, budget)
			}
			if mode == "segments" {
				c.SetBudget(980)
				if !c.Has("ordinary", 1) {
					t.Fatal("lost ordinary segment")
				}
			} else {
				err := c.MakeFileRoom(970, 0, 20, func() ([]FileCandidate, error) {
					return []FileCandidate{{
						LastUsed: time.Unix(1, 0),
						Evict:    func() (int64, error) { t.Fatal("older whole file evicted first"); return 0, nil },
					}}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if c.Has("a", 1) || c.Has("b", 1) || !c.Has("ordinary", 0) || c.Metrics().EvictedBytes != 20 {
				t.Fatal("expected only marked pieces to go")
			}
		})
	}
}

func TestPreviewHardBudget(t *testing.T) {
	c := previewCacheT(t, false, 2000)
	mustPut(t, c, "old", 0, make([]byte, 130))
	mustPut(t, c, "pinned", 0, make([]byte, 980))
	if err := c.Pin("pinned", "owner"); err != nil {
		t.Fatal(err)
	}
	putPicture(t, c, "a", 1, 1)
	c.mu.Lock()
	c.budget = 1000
	c.mu.Unlock()
	c.dropOverHardBudget()
	c.evictMu.Lock()
	c.drainPendingUnlinks()
	c.evictMu.Unlock()
	if c.Has("a", 1) || c.Has("old", 0) {
		t.Fatal("hard limit left unprotected entries")
	}
}

func TestPreviewUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*Cache)
	}{
		{"off", func(c *Cache) { c.SetPolicy(Policy{Mode: "off"}) }},
		{"unbounded", func(c *Cache) { c.SetBudget(0) }},
		{"unmeasured", func(c *Cache) { c.mu.Lock(); c.floorEnabled = true; c.mu.Unlock() }},
		{"failed", func(c *Cache) { c.SetDiskUsage(func() (int64, int64, error) { return 0, 0, os.ErrPermission }) }},
		{"failed pool", func(c *Cache) {
			c.SetFilePool(&fixedFilePool{})
			c.SetDiskUsage(func() (int64, int64, error) { return 0, 0, os.ErrPermission })
		}},
		{"full pool", func(c *Cache) { c.SetFilePool(&fixedFilePool{accounted: 1000}) }},
		{"blocked", func(c *Cache) { c.SetBlockCheck(func(string) bool { return true }) }},
		{"closed", func(c *Cache) { _ = c.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := previewCacheT(t, false, 1000)
			tc.setup(c)
			checkPreviewUnavailable(t, c)
		})
	}
	checkPreviewUnavailable(t, openT(t, t.TempDir(), 1000))
	checkPreviewUnavailable(t, OpenPassThrough("", nil))
	shared, _ := openSharedT(t, t.TempDir(), 1000, "a")
	checkPreviewUnavailable(t, shared)
}

func checkPreviewUnavailable(t *testing.T, c *Cache) {
	t.Helper()
	p := previews(c)
	if p.PreviewRoom("a", [8]byte{}, 10) || p.PutPreviewParts(t.Context(), "a", 0, [8]byte{}, nil, make([]byte, 10)) == nil {
		t.Fatal("unavailable cache accepted preview")
	}
}

func TestPreviewWriteRace(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	data := []byte("ordinary")
	mustPut(t, c, "a", 1, data)
	p := previews(c)
	if err := p.PutPreviewParts(t.Context(), "a", 1, [8]byte{}, nil, []byte{1}); !errors.Is(err, core.ErrPreviewTaken) {
		t.Fatalf("occupied slot: %v", err)
	}
	// Either write may reach the segment first. Playback owns the result.
	done := make(chan error, 1)
	go func() { done <- p.PutPreviewParts(t.Context(), "a", 3, [8]byte{}, nil, []byte{1}) }()
	mustPut(t, c, "a", 3, data)
	if err := <-done; err != nil && !errors.Is(err, core.ErrPreviewTaken) {
		t.Fatal(err)
	}
	putPicture(t, c, "a", 2, 1)
	c.beforeUnlink = func() { mustPut(t, c, "a", 2, data) }
	c.SetBudget(400)
	for _, seg := range []int{1, 2, 3} {
		if got, ok := c.Get("a", seg); !ok || !bytes.Equal(got, data) {
			t.Fatalf("ordinary write lost at %d", seg)
		}
	}
}

type previewPool struct {
	fixedFilePool
	before func()
}

func (pool *previewPool) WithAllocation(ctx context.Context, fn func(int64, int64, FileCandidates) error) error {
	if pool.before != nil {
		run := pool.before
		pool.before = nil
		run()
	}
	return pool.fixedFilePool.WithAllocation(ctx, fn)
}

func TestPreviewPublication(t *testing.T) {
	for _, mode := range []string{"playback", "budget", "pool", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			c := previewCacheT(t, false, 1000)
			pool := &previewPool{}
			c.SetFilePool(pool)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := previews(c)
			pool.before = func() {
				switch mode {
				case "playback":
					mustPut(t, c, "a", 1, []byte("play"))
				case "budget":
					c.SetBudget(400)
				case "pool":
					pool.accounted = 1000
				case "cancel":
					cancel()
				}
			}
			if err := p.PutPreviewParts(ctx, "a", 1, [8]byte{}, nil, make([]byte, 10)); err == nil || pool.before != nil {
				t.Fatal("write missed change before publication")
			}
			got, ok := c.Get("a", 1)
			if mode == "playback" {
				if !ok || string(got) != "play" {
					t.Fatal("overwrote playback")
				}
			} else if ok {
				t.Fatal("refused piece on disk")
			}
		})
	}
}

func TestPreviewNoChurn(t *testing.T) {
	for _, pooled := range []bool{false, true} {
		c := previewCacheT(t, pooled, 2000)
		mustPut(t, c, "old", 0, make([]byte, 5))
		mustPut(t, c, "large", 0, make([]byte, 995))
		if err := c.Pin("large", "owner"); err != nil {
			t.Fatal(err)
		}
		c.SetBudget(1000)
		checkPreviewUnavailable(t, c)
		if !c.Has("old", 0) || !c.Has("large", 0) || c.Metrics().EvictedBytes != 0 {
			t.Fatal("partial eviction on refusal")
		}
	}
}

func TestPreviewFloorAtWrite(t *testing.T) {
	for _, pooled := range []bool{false, true} {
		c := previewCacheT(t, pooled, 2000)
		v := &fakeVolume{total: 2000, cache: func() int64 { u, _ := c.Usage(); return u }}
		c.SetDiskUsage(v.usage)
		p := previews(c)
		calls := v.stats.Load()
		if !p.PreviewRoom("a", [8]byte{}, 10) || v.stats.Load() != calls {
			t.Fatal("room should use the last measurement")
		}
		v.other.Store(1800)
		if p.PutPreviewParts(t.Context(), "a", 1, [8]byte{}, nil, make([]byte, 10)) == nil || c.Has("a", 1) {
			t.Fatal("write ignored new disk limit")
		}
	}
}

func TestPreviewExpiry(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	now := time.Unix(100000, 0)
	c.now = func() time.Time { return now }
	c.SetPolicy(Policy{Retention: time.Hour})
	putPicture(t, c, "a", 1, 1)
	c.Sweep()
	if !c.Has("a", 1) {
		t.Fatal("fresh piece expired with no ordinary reads")
	}
	now = now.Add(2 * time.Hour)
	c.Sweep()
	if c.Has("a", 1) {
		t.Fatal("expired piece retained")
	}
}

func previewModes(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	t.Run("local", func(t *testing.T) { run(t, false) })
	t.Run("pool", func(t *testing.T) { run(t, true) })
}

func TestPreviewPlayingFilmSurvivesWrites(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		synctest.Test(t, func(t *testing.T) {
			c := previewCacheT(t, pooled, 2000)
			for i := range 98 {
				mustPut(t, c, "old", i, make([]byte, 10))
			}
			if err := c.Pin("film", livePlaybackPin); err != nil {
				t.Fatal(err)
			}
			putPicture(t, c, "film", 0, 1)
			putPicture(t, c, "film", 1, 1)
			c.SetBudget(1000)
			for i := range 200 {
				mustPut(t, c, "film", i+2, make([]byte, 4))
				synctest.Wait()
				if c.previewUsed.Load() != 20 || !c.Has("film", 0) || !c.Has("film", 1) || previews(c).PreviewRoom("film", [8]byte{1}, 1) {
					t.Fatalf("after %d writes: %d marked bytes, want 20", i+1, c.previewUsed.Load())
				}
			}
		})
	})
}

func TestPreviewEndedFilmGivesWay(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		c := previewCacheT(t, pooled, 2000)
		mustPut(t, c, "old", 0, make([]byte, 980))
		for _, id := range []string{"ended", "playing"} {
			if err := c.Pin(id, livePlaybackPin); err != nil {
				t.Fatal(err)
			}
		}
		putPicture(t, c, "ended", 0, 1)
		putPicture(t, c, "playing", 0, 1)
		c.SetBudget(1000)
		p := previews(c)
		if p.PreviewRoom("playing", [8]byte{1}, 10) {
			t.Fatal("would replace live pieces")
		}
		if err := c.Unpin("ended", livePlaybackPin); err != nil {
			t.Fatal(err)
		}
		if !p.PreviewRoom("playing", [8]byte{1}, 10) {
			t.Fatal("ended film still fills the share")
		}
		putPicture(t, c, "playing", 1, 1)
		if c.Has("ended", 0) || !c.Has("playing", 0) || !c.Has("old", 0) || c.previewUsed.Load() != 20 {
			t.Fatal("wrong replacement")
		}
	})
}

func TestPreviewMixedSizes(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		c := previewCacheT(t, pooled, 2000)
		for i, size := range []int{4, 9, 987} {
			mustPut(t, c, "old", i, make([]byte, size))
		}
		c.SetBudget(1000)
		if !previews(c).PreviewRoom("film", [8]byte{1}, 10) {
			t.Fatal("refused 13 bytes for 10")
		}
		putPicture(t, c, "film", 0, 1)
		if c.Has("old", 0) || c.Has("old", 1) || !c.Has("old", 2) || c.Metrics().EvictedBytes != 13 {
			t.Fatal("did not stop after two pieces")
		}
	})
}

func TestPreviewWholeFileBeforePlayingFilm(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	if err := c.Pin("film", livePlaybackPin); err != nil {
		t.Fatal(err)
	}
	putPicture(t, c, "film", 0, 1)
	c.SetFilePool(&fixedFilePool{accounted: 990})
	evicted := false
	if err := c.MakeFileRoom(990, 0, 10, func() ([]FileCandidate, error) {
		return []FileCandidate{{LastUsed: time.Unix(1, 0), Evict: func() (int64, error) { evicted = true; return 990, nil }}}, nil
	}); err != nil || !evicted || !c.Has("film", 0) {
		t.Fatalf("file eviction %v: %v", evicted, err)
	}
	if err := c.MakeFileRoom(990, 0, 10, nil); err != nil || c.Has("film", 0) {
		t.Fatalf("last resort: %v", err)
	}
}

func TestPreviewTrimCannotRefuseWrite(t *testing.T) {
	c := previewCacheT(t, true, 1000)
	putPicture(t, c, "film", 0, 1)
	if err := c.Pin("film", "owner"); err != nil {
		t.Fatal(err)
	}
	c.SetBudget(400)
	c.evictMu.Lock()
	defer c.evictMu.Unlock()
	mustPut(t, c, "film", 1, []byte{1})
	if err := c.MakeFileRoom(0, 0, 1, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewAnswers(t *testing.T) {
	c := previewCacheT(t, true, 500)
	p := previews(c)
	put := func(seg int) error {
		return p.PutPreviewParts(t.Context(), "film", seg, [8]byte{1}, nil, make([]byte, 10))
	}
	putPicture(t, c, "film", 0, 1)
	taken, full := put(0), put(1)
	p.PromotePreview("film", 0, [8]byte{1})
	c.evictMu.Lock()
	busy := put(1)
	c.evictMu.Unlock()
	if !errors.Is(taken, core.ErrPreviewTaken) || !errors.Is(full, core.ErrPreviewFull) || !errors.Is(busy, core.ErrPreviewBusy) {
		t.Fatalf("taken=%v full=%v busy=%v", taken, full, busy)
	}
	if err := put(1); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewRoomDoesNotUnpark(t *testing.T) {
	c := previewCacheT(t, false, 2000)
	mustPut(t, c, "film", 0, make([]byte, 1000))
	c.SetBudget(1000)
	c.mu.Lock()
	e := c.lru.tail
	c.lru.remove(e)
	c.parked.pushFront(e)
	e.parked, c.parkDirty = true, true
	c.mu.Unlock()
	if !previews(c).PreviewRoom("next", [8]byte{}, 10) || !e.parked {
		t.Fatal("room changed or missed parked piece")
	}
	// An earlier pass may already have consumed the unpark signal.
	c.mu.Lock()
	c.parkDirty = false
	c.mu.Unlock()
	putPicture(t, c, "next", 0, 1)
	if used, limit := c.Usage(); used > limit || c.Has("film", 0) {
		t.Fatalf("missed parked victim: %d/%d", used, limit)
	}
}

func TestPreviewMixedWrites(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		synctest.Test(t, func(t *testing.T) {
			c := previewCacheT(t, pooled, 1000)
			p := previews(c)
			rng := rand.New(rand.NewPCG(9, 7))
			if err := c.Pin("live", livePlaybackPin); err != nil {
				t.Fatal(err)
			}
			for i := range 300 {
				seg := rng.IntN(32)
				tag := [8]byte{byte(seg % 2)}
				switch rng.IntN(5) {
				case 0:
					p.PromotePreview("live", seg, tag)
				case 1, 2:
					err := p.PutPreviewParts(t.Context(), "live", seg, tag, nil, make([]byte, 1+rng.IntN(12)))
					if err != nil && !errors.Is(err, core.ErrPreviewTaken) && !errors.Is(err, core.ErrPreviewFull) {
						t.Fatal(err)
					}
				default:
					mustPut(t, c, "old", seg, make([]byte, 1+rng.IntN(96)))
				}
				synctest.Wait()
				checkInvariants(t, c)
				disk, n := diskUsage(t, c)
				if used, limit := c.Usage(); used != disk || used > limit || c.previewUsed.Load() > 20 || n != c.segCount {
					t.Fatalf("step %d: used %d, disk %d, marks %d, files %d", i, used, disk, c.previewUsed.Load(), n)
				}
			}
		})
	})
}

func TestPreviewSegmentLock(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		synctest.Test(t, func(t *testing.T) {
			c := previewCacheT(t, pooled, 1000)
			for _, cancelWait := range []bool{true, false} {
				ctx, cancel := context.WithCancel(t.Context())
				st := c.segmentLock("film", 0)
				st.Lock()
				done := make(chan error, 1)
				go func() { done <- previews(c).PutPreviewParts(ctx, "film", 0, [8]byte{}, nil, []byte{1}) }()
				synctest.Wait()
				if cancelWait {
					cancel()
				}
				st.Unlock()
				err := <-done
				cancel()
				if cancelWait && !errors.Is(err, context.Canceled) || !cancelWait && err != nil {
					t.Fatalf("cancel=%v: %v", cancelWait, err)
				}
			}
		})
	})
}

func TestPreviewPoolWait(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	pool := &previewPool{}
	c.SetFilePool(pool)
	pool.before = func() {
		owner := c.ownerLocks.key("film")
		if !owner.TryLock() {
			t.Fatal("waiting for the pool blocked owner clearing")
		}
		owner.Unlock()
		c.SetBlockCheck(func(id string) bool { return id == "film" })
	}
	err := previews(c).PutPreviewParts(t.Context(), "film", 0, [8]byte{}, nil, []byte{1})
	if !errors.Is(err, core.ErrPreviewFull) || c.Has("film", 0) {
		t.Fatalf("owner block missed: %v", err)
	}
}

func TestPreviewLiveShareAtWatermark(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		for _, reason := range []string{"owner", livePlaybackPin} {
			// The share holds four pictures. At 99%, only one fits
			// alongside the playback byte and its replacement reservation.
			for _, tc := range []struct{ percent, pictures int }{{90, 4}, {94, 4}, {96, 4}, {99, 1}} {
				t.Run(reason+"/"+strconv.Itoa(tc.percent), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						c := previewCacheT(t, pooled, 4000)
						if err := c.Pin("held", reason); err != nil {
							t.Fatal(err)
						}
						if err := c.Pin("film", livePlaybackPin); err != nil {
							t.Fatal(err)
						}
						mustPut(t, c, "held", 0, make([]byte, 20*tc.percent))
						mustPut(t, c, "old", 0, make([]byte, 10))
						mustPut(t, c, "old", 1, make([]byte, 1990-20*tc.percent))
						c.SetBudget(2000)
						p := previews(c)
						kept := 0
						for i := range 100 {
							if p.PreviewRoom("film", [8]byte{1}, 10) {
								kept++
								putPicture(t, c, "film", kept, 1)
							}
							mustPut(t, c, "film", 0, []byte{byte(i)})
							synctest.Wait()
							if !c.Has("film", 0) || !c.Has("film", kept) || c.previewUsed.Load() != int64(10*kept) {
								t.Fatalf("round %d: kept %d of %d bytes", i+1, c.previewUsed.Load(), 10*kept)
							}
						}
						if kept != tc.pictures {
							t.Fatalf("admitted %d pictures", kept)
						}
					})
				})
			}
		}
	})
}

func TestPreviewPlaybackTakesOnlyWhatItNeeds(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		synctest.Test(t, func(t *testing.T) {
			c := previewCacheT(t, pooled, 2000)
			if err := c.Pin("film", livePlaybackPin); err != nil {
				t.Fatal(err)
			}
			mustPut(t, c, "film", 0, make([]byte, 980))
			putPicture(t, c, "film", 1, 1)
			putPicture(t, c, "film", 2, 1)
			c.SetBudget(1000)
			mustPut(t, c, "film", 3, make([]byte, 4))
			synctest.Wait()
			if !c.Has("film", 0) || !c.Has("film", 1) || c.Has("film", 2) || !c.Has("film", 3) || c.previewUsed.Load() != 10 {
				t.Fatalf("playback should take just the newest picture, %d marked bytes left", c.previewUsed.Load())
			}
		})
	})
}

func TestPreviewProtectionShrank(t *testing.T) {
	c := previewCacheT(t, false, 2000)
	pool := &previewPool{}
	c.SetFilePool(pool)
	mustPut(t, c, "old", 0, make([]byte, 990))
	mustPut(t, c, "other", 0, make([]byte, 10))
	c.SetBudget(1000)
	protected := true
	c.Protect(func() map[string]bool { return map[string]bool{"old": protected} })
	pool.before = func() {
		// Another eviction has seen the smaller set and consumed
		// the unpark signal by the time the allocation lock is ours.
		protected = false
		c.refreshProtection()
		if _, err := c.evictSegmentsBefore(0, 0, time.Time{}, roomPolicy{}); err != nil {
			t.Fatal(err)
		}
	}
	p := previews(c)
	putPicture(t, c, "film", 0, 1)
	if !p.PreviewRoom("film", [8]byte{1}, 10) {
		t.Fatal("missed unprotected bytes")
	}
	putPicture(t, c, "film", 1, 1)
	if used, limit := c.Usage(); used > limit || c.Has("old", 0) || !c.Has("other", 0) {
		t.Fatalf("stale protection left %d/%d bytes", used, limit)
	}
}

func TestPreviewRefusedBeforeWrite(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	pool := &previewPool{fixedFilePool: fixedFilePool{accounted: 1000}}
	c.SetFilePool(pool)
	put := func() error {
		return previews(c).PutPreviewParts(t.Context(), "film", 0, [8]byte{}, nil, make([]byte, 10))
	}
	path := segPath(c, "film", 0)
	if err := put(); !errors.Is(err, core.ErrPreviewFull) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("known refusal created a directory: %v", err)
	}
	pool.accounted = 0
	c.Sweep()
	pool.before = func() {
		pool.accounted = 1000
		// A rename here would give a filesystem error.
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := put(); !errors.Is(err, core.ErrPreviewFull) || pool.before != nil {
		t.Fatalf("pool filled before rename: %v", err)
	}
}

func TestPreviewUnlinkAllowsPlayback(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		synctest.Test(t, func(t *testing.T) {
			c := previewCacheT(t, pooled, 2000)
			mustPut(t, c, "old", 0, make([]byte, 10))
			mustPut(t, c, "old", 1, make([]byte, 990))
			c.SetBudget(1000)
			called := false
			c.beforeUnlink = func() {
				c.beforeUnlink = nil
				called = true
				if c.roomUnlinkBytes != 10 || !c.evictMu.TryLock() {
					t.Fatal("preview unlink held eviction lock or lost pending bytes")
				}
				c.evictMu.Unlock()
				mustPut(t, c, "film", 1, []byte{1})
			}
			putPicture(t, c, "film", 0, 1)
			synctest.Wait()
			if !called || c.roomUnlinkBytes != 0 {
				t.Fatal("missing preview unlink or leaked charge")
			}
		})
	})
}

func TestPreviewOwnerKeepsIdleFilm(t *testing.T) {
	c := previewCacheT(t, false, 500)
	putPicture(t, c, "idle", 0, 1)
	if err := c.Pin("idle", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := c.Pin("film", livePlaybackPin); err != nil {
		t.Fatal(err)
	}
	p := previews(c)
	if p.PreviewRoom("film", [8]byte{}, 10) || !errors.Is(p.PutPreviewParts(t.Context(), "film", 0, [8]byte{}, nil, make([]byte, 10)), core.ErrPreviewFull) {
		t.Fatal("counted the owner's picture as replaceable")
	}
	c.SetBudget(400)
	if !c.Has("idle", 0) {
		t.Fatal("trim removed the owner's picture")
	}
}

func TestPreviewDeleting(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	pool := &previewPool{}
	c.SetFilePool(pool)
	var victim *entry
	pool.before = func() {
		mustPut(t, c, "film", 0, []byte("play"))
		c.mu.Lock()
		victim = c.rels["film"].segs[0]
		c.dropLocked(victim)
		c.mu.Unlock()
	}
	// First the removal starts during admission, then it is already
	// pending when the next write starts.
	for range 2 {
		err := previews(c).PutPreviewParts(t.Context(), "film", 0, [8]byte{}, nil, []byte{1})
		if !errors.Is(err, core.ErrPreviewBusy) {
			t.Fatalf("write during deletion: %v", err)
		}
	}
	if err := c.deleteFiles([]*entry{victim}, false); err != nil {
		t.Fatal(err)
	}
	putPicture(t, c, "film", 0, 1)
}

func TestPreviewOutstandingBytes(t *testing.T) {
	previewModes(t, func(t *testing.T, pooled bool) {
		c := previewCacheT(t, pooled, 2000)
		mustPut(t, c, "held", 0, make([]byte, 980))
		if err := c.Pin("held", "owner"); err != nil {
			t.Fatal(err)
		}
		c.SetBudget(1000)
		c.mu.Lock()
		c.segmentReserved, c.roomUnlinkBytes = 5, 6
		c.mu.Unlock()
		p := previews(c)
		if !p.PreviewRoom("film", [8]byte{}, 9) || p.PreviewRoom("film", [8]byte{}, 10) ||
			!errors.Is(p.PutPreviewParts(t.Context(), "film", 0, [8]byte{}, nil, make([]byte, 10)), core.ErrPreviewFull) {
			t.Fatal("expected nine bytes after reservations and pending removals")
		}
	})
}

func TestPreviewLastPieceAboveLowWatermark(t *testing.T) {
	c := previewCacheT(t, false, 2000)
	mustPut(t, c, "old", 0, make([]byte, 940))
	putPicture(t, c, "idle", 0, 1)
	c.SetBudget(1000)
	c.evictLocal(true)
	if !c.Has("old", 0) || c.Has("idle", 0) {
		t.Fatal("sweep should keep the last ordinary piece if it fits")
	}
}

type cancelOnRename struct {
	context.Context
	path   string
	cancel func()
	t      *testing.T
}

func (ctx cancelOnRename) Err() error {
	if info, err := os.Stat(ctx.path); err == nil && !info.IsDir() {
		// Leave a nonempty directory where rollback will try to unlink.
		if err := os.Rename(ctx.path, ctx.path+".saved"); err != nil {
			ctx.t.Fatal(err)
		}
		if err := os.Mkdir(ctx.path, 0700); err != nil {
			ctx.t.Fatal(err)
		}
		if err := os.Rename(ctx.path+".saved", filepath.Join(ctx.path, "piece")); err != nil {
			ctx.t.Fatal(err)
		}
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestPreviewFailedRollback(t *testing.T) {
	c := previewCacheT(t, false, 1000)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fault := cancelOnRename{ctx, segPath(c, "film", 0), cancel, t}
	err := previews(c).PutPreviewParts(fault, "film", 0, [8]byte{}, nil, make([]byte, 10))
	if err == nil || errors.Is(err, context.Canceled) || ctx.Err() == nil || c.ReleaseBytes("film") != 10 || c.previewUsed.Load() != 0 || c.segCount != 1 {
		t.Fatalf("failed rollback must charge one ordinary piece: %v", err)
	}
}

func TestPreviewEmptyPromotion(t *testing.T) {
	// With no marks, not even the index need be initialized.
	if previews(new(Cache)).PromotePreview("film", 0, [8]byte{}) {
		t.Fatal("promoted a missing piece")
	}
}
