package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/kindstream"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
)

const releaseConsumer = "community.example.music"

func searchedRelease(t *testing.T, kr *adapters.KindResolver) core.SourceCandidate {
	t.Helper()
	res, err := kr.ResolveSourcesWithResult(t.Context(), releaseConsumer, core.SourceQuery{
		Kind: "indexer_search", Query: "Air Moon Safari", Category: "3000",
		Lookup: &core.SourceLookup{Type: "album", Fields: map[string]string{"title": "Moon Safari"}},
	})
	if err != nil || len(res.Candidates) != 1 {
		t.Fatalf("search = %+v, %v", res, err)
	}
	return res.Candidates[0]
}

// A source plugin that must fetch or build a release first answers pending
// from its files and open routes: Ether runs the job it names once for the
// release, says started meanwhile, and serves the finished file from the
// plugin's own cache.
func TestCategorySourcePreparesReleaseInItsOwnJob(t *testing.T) {
	env := newStreamTestEnv(t)
	cache, err := blobcache.Open(filepath.Join(t.TempDir(), "files"), blobcache.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	payload := bytes.Repeat([]byte("made-by-the-plugin-"), 1024)

	const pending = `{"pending":true,"retryInMs":1000,"job":"/ether/job/make","label":"Making it"}`
	var blob atomic.Value
	var jobs atomic.Int32
	payloads := make(chan json.RawMessage, 4)
	finish := make(chan struct{})
	rec := installCategorySource(t, env, "example.com", func(ctx context.Context, req plugins.Request) (plugins.Response, error) {
		made, _ := blob.Load().(string)
		switch req.Path {
		case "/ether/search":
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"streams":[{"name":"Engine","ether":{"lazy":true,"id":"r1","releaseName":"Air - Moon Safari"}}]}`)}, nil
		case "/ether/job/make":
			jobs.Add(1)
			payloads <- req.Body
			select {
			case <-finish:
			case <-ctx.Done():
			}
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"done":true}`)}, nil
		case "/ether/files/r1":
			if made == "" {
				return plugins.Response{Status: 200, Body: json.RawMessage(pending)}, nil
			}
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"files":[{"path":"made.bin"}]}`)}, nil
		case "/ether/open/r1":
			if made == "" {
				return plugins.Response{Status: 200, Body: json.RawMessage(pending)}, nil
			}
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"blobRef":"` + made + `"}`)}, nil
		}
		return plugins.Response{Status: 404}, nil
	})
	kr := adapters.NewKindResolver(adapters.KindResolverDeps{Manager: env.mgr, Indexer: env.sources, Sources: env.sources, Resolver: env.res, Engine: env.media, Blobs: cache})
	cand := searchedRelease(t, kr)

	for range 2 {
		res, err := kr.ResolveSourcesWithResult(t.Context(), releaseConsumer, core.SourceQuery{Kind: "release_files", Candidate: &cand})
		if err != nil || !res.Started || len(res.Candidates) > 0 && len(res.Candidates[0].Files) > 0 {
			t.Fatalf("release_files while preparing = %+v, %v", res, err)
		}
	}
	if _, err := kr.OpenPluginReleaseFile(t.Context(), releaseConsumer, *cand.PluginRelease, "made.bin"); !errors.Is(err, core.ErrPreparing) {
		t.Fatalf("open while preparing: %v", err)
	}
	if got := string(<-payloads); got != `{"release":"r1"}` {
		t.Fatalf("job payload = %s", got)
	}

	library := cache.Namespace("pk-engine", blobcache.Quota{})
	cache.BindPluginLibrary(rec.ID, "pk-engine")
	ref, err := library.Put(t.Context(), "made.bin", bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatal(err)
	}
	blob.Store(string(ref))
	close(finish)

	files, err := kr.ResolveSources(t.Context(), releaseConsumer, core.SourceQuery{Kind: "release_files", Candidate: &cand})
	if err != nil || len(files) != 1 || len(files[0].Files) != 1 {
		t.Fatalf("release_files once made = %+v, %v", files, err)
	}
	media, err := kr.OpenPluginReleaseFile(t.Context(), releaseConsumer, *cand.PluginRelease, "made.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	got, err := io.ReadAll(io.NewSectionReader(media, 0, media.Size()))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read %d bytes, %v; want %d", len(got), err, len(payload))
	}
	if jobs.Load() != 1 {
		t.Fatalf("the job ran %d times, want once", jobs.Load())
	}

	// Another plugin's cached file is never served in this plugin's name.
	other := cache.Namespace("pk-other", blobcache.Quota{})
	cache.BindPluginLibrary("community.example.other", "pk-other")
	foreign, err := other.Put(t.Context(), "private.bin", bytes.NewReader([]byte("someone else's")), 14)
	if err != nil {
		t.Fatal(err)
	}
	blob.Store(string(foreign))
	if _, err := kr.OpenPluginReleaseFile(t.Context(), releaseConsumer, *cand.PluginRelease, "made.bin"); !errors.Is(err, kindstream.ErrPluginAnswer) {
		t.Fatalf("open of another plugin's file: %v", err)
	}
}
