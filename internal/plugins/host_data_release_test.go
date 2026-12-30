package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/core"
)

type releaseMedia struct{ *bytes.Reader }

func (releaseMedia) Name() string      { return "disc.cue" }
func (releaseMedia) MIME() string      { return "application/octet-stream" }
func (releaseMedia) Close() error      { return nil }
func (releaseMedia) ReleaseID() string { return "r1" }

// http.fetchToCache saves one file of a source plugin's release: the bytes come
// from that plugin, the digests and the library are the caller's, and the
// caller needs sources permission instead of the source's network hosts.
func TestFetchToCacheStoresAPluginRelease(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	rec := installContent(t, env)
	setSources := func(level string) {
		t.Helper()
		rec.Manifest.Ether.Permissions.Sources = level
		var err error
		if rec.ManifestRaw, err = json.Marshal(rec.Manifest); err != nil {
			t.Fatal(err)
		}
		if err = env.m.store.upsert(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	setSources("search")

	const body = "123456789"
	var stored bytes.Buffer
	var asked []string
	var openErr error
	env.m.SetKindBackends(KindBackends{
		CachePut: func(_ context.Context, _, library, name string, r io.Reader) (string, error) {
			stored.Reset()
			_, err := io.Copy(&stored, r)
			return "blob:" + library + "/" + name, err
		},
		OpenRelease: func(_ context.Context, caller string, ref core.PluginReleaseRef, file string) (core.MediaSource, error) {
			asked = append(asked, caller+" "+ref.Plugin+" "+ref.ID+" "+file)
			return releaseMedia{bytes.NewReader([]byte(body))}, openErr
		},
	})
	h := env.m.HostFor(rec.ID)
	library := core.PluginLibraryKey(rec.ID, "recording")
	fetch := func(extra string) (FetchCacheResult, error) {
		raw := json.RawMessage(`[{"release":{"plugin":"community.example.engine","id":"r1"},"file":"disc.cue","libraryKey":"` + library + `","name":"disc.cue"` + extra + `}]`)
		out, err := CallDataHost(ctx, h, "http.fetchToCache", raw)
		if err != nil {
			return FetchCacheResult{}, err
		}
		var got FetchCacheResult
		return got, json.Unmarshal(out, &got)
	}

	got, err := fetch("")
	if err != nil {
		t.Fatal(err)
	}
	if got.Blob != "blob:"+library+"/disc.cue" || got.Size != 9 || got.CRC32 != "cbf43926" || got.SHA1 != "f7c3bc1d808e04732adf679965ccc34ca7ae3441" || stored.String() != body {
		t.Fatalf("result = %+v, stored %q", got, stored.String())
	}
	if want := rec.ID + " community.example.engine r1 disc.cue"; len(asked) != 1 || asked[0] != want {
		t.Fatalf("opened %q, want %q", asked, want)
	}

	for _, extra := range []string{`,"url":"https://data.example.test/x"`, `,"member":"a.bin"`, `,"resume":true`, `,"connections":4`} {
		if _, err := fetch(extra); err == nil {
			t.Errorf("a release was fetched with %s", extra)
		}
	}
	openErr = core.PreparingFromPending(1000)
	if _, err := fetch(""); !errors.Is(err, core.ErrPreparing) {
		t.Fatalf("while preparing: %v", err)
	}
	openErr = nil
	setSources("none")
	if _, err := fetch(""); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("without sources permission: %v", err)
	}
	if len(asked) != 2 {
		t.Fatalf("opened %d times, want 2", len(asked))
	}
}

// shortMedia announces more bytes than it has.
type shortMedia struct {
	releaseMedia
	size int64
}

func (m shortMedia) Size() int64 { return m.size }

// A release file that ends early, or one the library has no room for, is an
// error and leaves nothing in the calling plugin's cache.
func TestFetchToCacheKeepsNoPartOfAPluginRelease(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	rec := installContent(t, env)
	rec.Manifest.Ether.Permissions.Sources = "search"
	var err error
	if rec.ManifestRaw, err = json.Marshal(rec.Manifest); err != nil {
		t.Fatal(err)
	}
	if err = env.m.store.upsert(ctx, rec); err != nil {
		t.Fatal(err)
	}
	cache, err := blobcache.Open(t.TempDir(), blobcache.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	library := core.PluginLibraryKey(rec.ID, "recording")
	files := cache.Namespace(library, blobcache.Quota{})

	const body = "123456789"
	var limit int64
	media := core.MediaSource(releaseMedia{bytes.NewReader([]byte(body))})
	env.m.SetKindBackends(KindBackends{
		CacheLimit: func(string, string) int64 { return limit },
		CachePut: func(ctx context.Context, _, _, name string, r io.Reader) (string, error) {
			size := int64(-1)
			if known, ok := r.(interface{ ExpectedSize() int64 }); ok {
				size = known.ExpectedSize()
			}
			ref, err := files.Put(ctx, name, r, size)
			return string(ref), err
		},
		OpenRelease: func(context.Context, string, core.PluginReleaseRef, string) (core.MediaSource, error) {
			return media, nil
		},
	})
	h := env.m.HostFor(rec.ID)
	fetch := func() error {
		_, err := h.(*host).HTTPFetchToCache(ctx, FetchCacheRequest{
			Release: &core.PluginReleaseRef{Plugin: "community.example.engine", ID: "r1"}, File: "disc.cue",
			LibraryKey: library, Name: "disc.cue",
		})
		return err
	}
	empty := func(when string) {
		t.Helper()
		if held, blobs := files.Stats(); held != 0 || blobs != 0 {
			t.Fatalf("%s: %d bytes in %d blobs were kept", when, held, blobs)
		}
	}

	whole := media
	media = shortMedia{releaseMedia{bytes.NewReader([]byte(body))}, int64(len(body)) + 1}
	if err := fetch(); err == nil {
		t.Fatal("a file that ended early was saved")
	}
	empty("short read")

	media, limit = whole, int64(len(body))-1
	if err := fetch(); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("a full library: %v", err)
	}
	empty("full library")

	limit = int64(len(body))
	if err := fetch(); err != nil {
		t.Fatalf("a file that just fits: %v", err)
	}
	if held, blobs := files.Stats(); held != int64(len(body)) || blobs != 1 {
		t.Fatalf("saved %d bytes in %d blobs", held, blobs)
	}
}
