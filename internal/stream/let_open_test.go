package stream

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// While somebody waits for a picture, a running film orders only what it needs
// soon. It goes on as soon as nobody waits any more.
func TestARunningFilmLetsAnotherTitleOpen(t *testing.T) {
	const near, reserve = core.PriorityReadahead, core.PriorityPrefetch
	for _, tc := range []struct {
		name  string
		prio  core.Priority
		read  time.Duration // the player gets there
		setup func(e *Engine, film, other *source)
		held  bool
	}{
		{"nobody waits", near, time.Minute, func(*Engine, *source, *source) {}, false},
		{"another has nothing in hand", near, time.Minute, func(_ *Engine, _, other *source) { other.waits.Store(true) }, true},
		{"its reserve", reserve, 0, func(_ *Engine, _, other *source) { other.waits.Store(true) }, true},
		{"it needs the article soon", near, 5 * time.Second, func(_ *Engine, _, other *source) { other.waits.Store(true) }, false},
		{"it waits itself", near, time.Minute, func(_ *Engine, film, _ *source) { film.waits.Store(true) }, false},
		{"the other is paused", near, time.Minute, func(_ *Engine, _, other *source) {
			other.waits.Store(true)
			other.playPaused.Store(true)
		}, false},
		{"the other has stopped reading", near, time.Minute, func(_ *Engine, _, other *source) {
			other.waits.Store(true)
			other.lastRead.Store(time.Now().Add(-activeStreamWindow).UnixNano())
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeFetcher()
				e := newTestEngine(t, f, &memSegmentCache{}, Options{})
				film := openSource(t, e, "film", post(t, f, 50<<10, postFile{name: "film.mkv", data: mkvBytes(9, 500<<10)})).(*source)
				other := openSource(t, e, "other", post(t, f, 50<<10, postFile{name: "other.mkv", data: mkvBytes(5, 500<<10)})).(*source)
				other.lastRead.Store(time.Now().UnixNano())
				tc.setup(e, film, other)
				read, start := time.Now().Add(tc.read), time.Now()
				var took time.Duration
				var wg sync.WaitGroup
				wg.Go(func() {
					if _, err := e.segment(t.Context(), film.rel, film.rel.files[0], 5, tc.prio, fetchOpts{
						cacheID: "film", meter: &film.meter, near: func() time.Duration { return time.Until(read) },
					}); err != nil {
						t.Error(err)
					}
					took = time.Since(start)
				})
				time.Sleep(3 * time.Second)
				other.waits.Store(false)
				wg.Wait()
				if held := took >= 3*time.Second; held != tc.held || took > 3*time.Second+letOpenCheck {
					t.Errorf("ordered after %s, held back: %v, want %v", took, held, tc.held)
				}
			})
		})
	}
}

// A title that is being opened has no reads of its player yet.
func TestAnOpeningTitleCountsAsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeFetcher()
		f.latency = 2 * time.Second
		e := newTestEngine(t, f, &memSegmentCache{}, Options{})
		nzb := post(t, f, 50<<10, postFile{name: "other.mkv", data: mkvBytes(5, 500<<10)})
		rel, err := e.acquire(nzb)
		if err != nil {
			t.Fatal(err)
		}
		defer e.release(rel)
		var wg sync.WaitGroup
		for _, tc := range []struct {
			name string
			ctx  context.Context
			slot int
			want bool
		}{
			{"opening", core.WithStartupArticle(t.Context()), 0, true},
			{"filling the store", core.WithStartupArticle(core.WithUsenetCacheFill(t.Context())), 1, false},
			{"an ordinary read", t.Context(), 2, false},
		} {
			wg.Go(func() {
				if _, err := e.segment(tc.ctx, rel, rel.files[0], tc.slot, core.PriorityLive, fetchOpts{cacheID: "other"}); err != nil {
					t.Error(tc.name, err)
				}
			})
			time.Sleep(time.Second)
			if got := e.anotherWaits(nil); got != tc.want {
				t.Errorf("%s: somebody waits: %v, want %v", tc.name, got, tc.want)
			}
			wg.Wait()
			if e.anotherWaits(nil) {
				t.Errorf("%s: still waiting afterwards", tc.name)
			}
		}
	})
}
