package stream

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/nzb"
	"github.com/braedonsaunders/ether/internal/segcache"
	"github.com/braedonsaunders/ether/internal/vault"
)

// waitPersisted returns once no article is being fetched or written to disk.
// Each yield lets a pending write finish; nothing here measures time.
func waitPersisted(e *Engine) {
	for {
		e.mu.Lock()
		idle := len(e.flights) == 0 && e.persistBytes == 0 && len(e.persisting) == 0
		e.mu.Unlock()
		if idle {
			return
		}
		runtime.Gosched()
	}
}

// readRanges reads src start to end the way a player does: one byte range
// after another, through the context a playback session passes.
func readRanges(t *testing.T, ctx context.Context, src core.MediaSource, chunk int) []byte {
	t.Helper()
	reader, ok := src.(core.ContextReaderAt)
	if !ok {
		t.Fatalf("%T reads without a context", src)
	}
	out := make([]byte, 0, src.Size())
	buf := make([]byte, chunk)
	for off := int64(0); off < src.Size(); {
		n, err := reader.ReadAtContext(ctx, buf, off)
		out = append(out, buf[:n]...)
		off += int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read at %d: %v", off, err)
		}
	}
	return out
}

func playbackContext(t *testing.T, playID string) context.Context {
	return core.WithPlaybackRead(t.Context(), core.PlaybackRead{PlayID: playID})
}

// Two viewers of one episode, the second one well behind the first. The
// first plays the release one indexer listed, directly by byte range. The
// second was given the same posting from another indexer: another release ID
// and another NZB file (its files listed in a different order), opened the
// way a remux session opens a vaulted release. Every article must come from
// the providers once, and both viewers must get the exact file.
func TestStaggeredViewersOfOnePostingFetchEachArticleOnce(t *testing.T) {
	f := newFakeFetcher()
	episode := mkvBytes(11, 6<<20)
	extras := randBytes(12, 300<<10)
	video := postFile{name: "Show.S01E01.1080p.mkv", data: episode}
	nfo := postFile{name: "Show.S01E01.1080p.nfo", data: extras}
	first := post(t, f, 256<<10, video, nfo)
	second := post(t, f, 256<<10, nfo, video) // same articles, listed differently
	if bytes.Equal(first, second) {
		t.Fatal("the two listings must differ")
	}
	articles := len(f.articles)

	cache, err := segcache.Open(t.TempDir(), 1<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	e := newTestEngine(t, f, cache, Options{HotBufferBytes: 1 << 20})

	// Viewer A: direct play of the first listing.
	a, err := e.Open(t.Context(), "indexer-one-release", first)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if got := readRanges(t, playbackContext(t, "fire-tv"), a, 1<<20); !bytes.Equal(got, episode) {
		t.Fatal("viewer A got the wrong bytes")
	}
	waitPersisted(e)
	afterA := f.totalCalls()

	// Viewer B, still while A plays: the vault holds the first listing, and
	// the resolver's payload is the second listing.
	doc, err := nzb.Parse(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.OpenRecordAlias(t.Context(), "indexer-two-release", "vault:posting", &vault.Record{NZB: doc}, second)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got := readRanges(t, playbackContext(t, "roku"), b, 32<<10); !bytes.Equal(got, episode) {
		t.Fatal("viewer B got the wrong bytes")
	}
	waitPersisted(e)

	if got := f.totalCalls(); got > articles {
		t.Fatalf("providers were asked for %d articles (%d by viewer A), want at most the %d unique articles", got, afterA, articles)
	}
	if got := f.totalCalls() - afterA; got != 0 {
		t.Fatalf("viewer B fetched %d articles viewer A had already cached", got)
	}

	// What the dashboard reports per viewer: A's bytes came from the
	// providers, all of B's from the cache.
	served, fetched := a.(core.SessionSourceReporter).SessionSourceBytes("fire-tv")
	if served != int64(len(episode)) || fetched == 0 {
		t.Fatalf("viewer A: served %d, fetched %d; want %d served, fetched from providers", served, fetched, len(episode))
	}
	served, fetched = b.(core.SessionSourceReporter).SessionSourceBytes("roku")
	if served != int64(len(episode)) || fetched != 0 {
		t.Fatalf("viewer B: served %d, fetched %d; want %d served, none fetched", served, fetched, len(episode))
	}
}

// The same listing played by two sessions shares one source (playback opens
// it once per release and NZB). The second viewer, behind the first, reads
// the first one's articles from the cache, and each session's counts are its
// own.
func TestStaggeredSessionsOfOneSourceFetchEachArticleOnce(t *testing.T) {
	f := newFakeFetcher()
	episode := mkvBytes(21, 6<<20)
	doc := post(t, f, 256<<10, postFile{name: "Show.S01E02.1080p.mkv", data: episode})
	cache, err := segcache.Open(t.TempDir(), 1<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	e := newTestEngine(t, f, cache, Options{HotBufferBytes: 1 << 20})
	src := openSource(t, e, "release", doc)

	if got := readRanges(t, playbackContext(t, "direct-play"), src, 1<<20); !bytes.Equal(got, episode) {
		t.Fatal("first viewer got the wrong bytes")
	}
	waitPersisted(e)
	afterFirst := f.totalCalls()
	if got := readRanges(t, playbackContext(t, "remux"), src, 32<<10); !bytes.Equal(got, episode) {
		t.Fatal("second viewer got the wrong bytes")
	}
	waitPersisted(e)
	if got, want := f.totalCalls(), len(f.articles); afterFirst != want || got != want {
		t.Fatalf("providers were asked for %d articles (%d by the first viewer), want %d", got, afterFirst, want)
	}
	reporter := src.(core.SessionSourceReporter)
	if served, fetched := reporter.SessionSourceBytes("direct-play"); served != int64(len(episode)) || fetched == 0 {
		t.Fatalf("first viewer: served %d, fetched %d", served, fetched)
	}
	if served, fetched := reporter.SessionSourceBytes("remux"); served != int64(len(episode)) || fetched != 0 {
		t.Fatalf("second viewer: served %d, fetched %d; want every byte from the cache", served, fetched)
	}
}

// After a restart, another indexer's listing of a posting still reads what
// the first listing cached before it: the file homes are kept beside the
// cache and read on the first lookup. Homes of a release the cache evicted
// are dropped instead.
func TestAnotherListingReadsWhatWasCachedBeforeARestart(t *testing.T) {
	for _, evicted := range []bool{false, true} {
		name := "cached"
		if evicted {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeFetcher()
			episode := mkvBytes(31, 6<<20)
			video := postFile{name: "Show.S01E03.1080p.mkv", data: episode}
			nfo := postFile{name: "Show.S01E03.1080p.nfo", data: randBytes(32, 300<<10)}
			first := post(t, f, 256<<10, video, nfo)
			second := post(t, f, 256<<10, nfo, video)
			dir, homes := t.TempDir(), t.TempDir()
			opts := Options{HotBufferBytes: 1 << 20, FileHomesDir: homes}

			cache, err := segcache.Open(dir, 1<<30, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := New(f, cache, opts, nil)
			a, err := before.Open(t.Context(), "indexer-one-release", first)
			if err != nil {
				t.Fatal(err)
			}
			if got := readRanges(t, playbackContext(t, "fire-tv"), a, 1<<20); !bytes.Equal(got, episode) {
				t.Fatal("viewer A got the wrong bytes")
			}
			waitPersisted(before)
			_ = a.Close()
			_ = before.Close()
			if evicted {
				if err := cache.Remove("indexer-one-release"); err != nil {
					t.Fatal(err)
				}
			}
			_ = cache.Close()

			// Restart: a new cache and engine over the same directories.
			cache, err = segcache.Open(dir, 1<<30, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cache.Close() })
			if err := cache.Account(t.Context()); err != nil {
				t.Fatal(err)
			}
			after := newTestEngine(t, f, cache, opts)
			if after.homes.store.loaded {
				t.Fatal("file homes were read at startup")
			}
			doc, err := nzb.Parse(first)
			if err != nil {
				t.Fatal(err)
			}
			fetched := f.totalCalls()
			b, err := after.OpenRecordAlias(t.Context(), "indexer-two-release", "vault:posting", &vault.Record{NZB: doc}, second)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if got := readRanges(t, playbackContext(t, "roku"), b, 32<<10); !bytes.Equal(got, episode) {
				t.Fatal("viewer B got the wrong bytes")
			}
			waitPersisted(after)
			fetched = f.totalCalls() - fetched
			if !evicted && fetched != 0 {
				t.Fatalf("viewer B fetched %d articles cached before the restart", fetched)
			}
			if evicted {
				if want := (len(episode) + 256<<10 - 1) / (256 << 10); fetched != want {
					t.Fatalf("viewer B fetched %d articles, want all %d: nothing was cached", fetched, want)
				}
				after.homes.mu.Lock()
				defer after.homes.mu.Unlock()
				for _, list := range after.homes.homes.All() {
					for _, home := range list {
						if home.cacheID == "indexer-one-release" {
							t.Fatal("kept a home of an evicted release")
						}
					}
				}
			}
		})
	}
}
