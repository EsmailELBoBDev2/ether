package adapters_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
)

func cacheOnlyManifest(id, version string, withLibrary bool) map[string]any {
	kind := recordingsKindDecl(withLibrary)
	delete(kind, "sync")
	delete(kind["browse"].(map[string]any), "liveSearch")
	return map[string]any{
		"id":      id,
		"version": version,
		"name":    "Recordings finder",
		"ether": map[string]any{
			"protocol":     1,
			"kind":         "content",
			"summary":      "Finds field recordings",
			"runtime":      map[string]any{"kind": "hosted", "entry": "dist/plugin.js"},
			"capabilities": []string{"kind_resolver"},
			"strings":      map[string]any{"en": "i18n/en.json"},
			"contributes":  map[string]any{"mediaKinds": []map[string]any{kind}},
		},
	}
}

var cacheOnlyFiles = map[string][]byte{"i18n/en.json": []byte(`{"lib_name":"Field Recordings"}`)}

func TestKindWithoutLibraryKeepsItsOwnCache(t *testing.T) {
	h := newKindTestHarness(t, 0, nil)
	ctx := t.Context()
	const id = "community.example.finder"
	key := core.PluginLibraryKey(id, "recordings")
	put, open, _ := h.blobs.HostBackends(h.catalog.QuotaFor)
	held := func(ref string) bool {
		f, err := open(ctx, id, ref)
		if err == nil {
			_ = f.Close()
		}
		return err == nil
	}

	installStudioManifest(t, h.mgr, cacheOnlyManifest(id, "1.0.0", false), cacheOnlyFiles)
	if !h.catalog.OwnsCacheLibrary(id, key) {
		t.Fatal("a kind without a library cannot use its cache")
	}
	if _, err := os.Stat(filepath.Join(h.blobDir, key)); !os.IsNotExist(err) {
		t.Fatalf("installing created a cache folder before a file was saved: %v", err)
	}
	if libs, err := h.libs.List(ctx); err != nil || len(libs) != 2 {
		t.Fatalf("a kind without a library added one: %+v %v", libs, err)
	}
	ref, err := put(ctx, id, key, "list.json", strings.NewReader("where things are"))
	if err != nil {
		t.Fatal(err)
	}

	// A second catalogue over the same stores is what a restart builds.
	again := adapters.AttachKindCatalog(ctx, adapters.KindCatalogDeps{
		Manager: h.mgr, Libraries: h.libs, Items: h.items, Blobs: h.blobs, BlobDir: h.blobDir,
	})
	if !again.OwnsCacheLibrary(id, key) || !held(ref) {
		t.Fatal("the cache was lost over a restart")
	}

	if err := h.mgr.Remove(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if h.catalog.OwnsCacheLibrary(id, key) || held(ref) {
		t.Fatal("removing the plugin left its cached files")
	}
}

func TestKindThatGivesUpItsLibraryKeepsItsCache(t *testing.T) {
	h := newKindTestHarness(t, 0, nil)
	ctx := t.Context()
	const id = "community.example.finder"
	key := core.PluginLibraryKey(id, "recordings")
	put, open, _ := h.blobs.HostBackends(h.catalog.QuotaFor)

	installStudioManifest(t, h.mgr, cacheOnlyManifest(id, "1.0.0", true), cacheOnlyFiles)
	if libs, err := h.libs.List(ctx); err != nil || len(libs) != 3 {
		t.Fatalf("the library is missing: %+v %v", libs, err)
	}
	ref, err := put(ctx, id, key, "list.json", strings.NewReader("where things are"))
	if err != nil {
		t.Fatal(err)
	}
	installStudioManifest(t, h.mgr, cacheOnlyManifest(id, "1.1.0", false), cacheOnlyFiles)
	if libs, err := h.libs.List(ctx); err != nil || len(libs) != 2 {
		t.Fatalf("the library stayed: %+v %v", libs, err)
	}
	f, err := open(ctx, id, ref)
	if err != nil || !h.catalog.OwnsCacheLibrary(id, key) {
		t.Fatalf("the cached files went with the library: %v", err)
	}
	_ = f.Close()
}

func TestCacheKeyOfAnotherPluginIsRefused(t *testing.T) {
	for _, withLibrary := range []bool{false, true} {
		h := newKindTestHarness(t, 0, nil)
		// Both ids give the same cache key.
		const first, second = "community.example.field-finder", "community.example.field.finder"
		key := core.PluginLibraryKey(first, "recordings")
		if key != core.PluginLibraryKey(second, "recordings") {
			t.Fatal("the ids no longer collide")
		}
		installStudioManifest(t, h.mgr, cacheOnlyManifest(first, "1.0.0", withLibrary), cacheOnlyFiles)
		installStudioManifest(t, h.mgr, cacheOnlyManifest(second, "1.0.0", false), cacheOnlyFiles)
		if !h.catalog.OwnsCacheLibrary(first, key) || h.catalog.OwnsCacheLibrary(second, key) {
			t.Fatalf("library=%v: the second plugin can use the first one's cache", withLibrary)
		}
		put, open, _ := h.blobs.HostBackends(h.catalog.QuotaFor)
		ref, err := put(t.Context(), first, key, "list.json", strings.NewReader("where things are"))
		if err != nil {
			t.Fatal(err)
		}
		if err := h.mgr.Remove(t.Context(), second, false); err != nil {
			t.Fatal(err)
		}
		f, err := open(t.Context(), first, ref)
		if err != nil {
			t.Fatalf("library=%v: removing the second plugin took the first one's files: %v", withLibrary, err)
		}
		_ = f.Close()
	}
}

// A plugin that holds a key without a library loses it to another plugin's
// library, which starts without its files. It keeps it against another plugin
// that only asks for a cache later, even one installed first.
func TestCacheKeyHasOneHolder(t *testing.T) {
	const holder, other = "community.example.field-finder", "community.example.field.finder"
	key := core.PluginLibraryKey(holder, "recordings")
	for _, withLibrary := range []bool{true, false} {
		h := newKindTestHarness(t, 0, nil)
		early := cacheOnlyManifest(other, "1.0.0", false)
		kind := early["ether"].(map[string]any)["contributes"].(map[string]any)["mediaKinds"].([]map[string]any)[0]
		kind["key"] = "drafts"
		installStudioManifest(t, h.mgr, early, cacheOnlyFiles)
		installStudioManifest(t, h.mgr, cacheOnlyManifest(holder, "1.0.0", false), cacheOnlyFiles)
		put, open, _ := h.blobs.HostBackends(h.catalog.QuotaFor)
		ref, err := put(t.Context(), holder, key, "list.json", strings.NewReader("where things are"))
		if err != nil {
			t.Fatal(err)
		}
		// The update keeps the kind it had and adds one with the holder's key.
		update := cacheOnlyManifest(other, "1.1.0", withLibrary)
		kinds := update["ether"].(map[string]any)["contributes"].(map[string]any)
		kinds["mediaKinds"] = append(kinds["mediaKinds"].([]map[string]any), kind)
		installStudioManifest(t, h.mgr, update, cacheOnlyFiles)
		if h.catalog.OwnsCacheLibrary(other, key) != withLibrary || h.catalog.OwnsCacheLibrary(holder, key) == withLibrary {
			t.Fatalf("library=%v: holder %v, other %v", withLibrary, h.catalog.OwnsCacheLibrary(holder, key), h.catalog.OwnsCacheLibrary(other, key))
		}
		f, err := open(t.Context(), holder, ref)
		if err == nil {
			_ = f.Close()
		}
		if (err == nil) == withLibrary {
			t.Fatalf("library=%v: the holder's file: %v", withLibrary, err)
		}
		if withLibrary {
			// Nor does it reach what the library's plugin saves there.
			theirs, err := put(t.Context(), other, key, "theirs.json", strings.NewReader("the library's own"))
			if err != nil {
				t.Fatal(err)
			}
			if f, err := open(t.Context(), holder, theirs); err == nil {
				_ = f.Close()
				t.Fatal("the former holder still opens the library's files")
			}
		}
	}
}
