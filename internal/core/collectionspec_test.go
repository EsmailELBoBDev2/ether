package core

import "testing"

func TestPluginMediaTypeRoundTrip(t *testing.T) {
	mt := PluginMediaType("audiobookshelf", "audiobooks")
	if mt != "plugin:audiobookshelf:audiobooks" {
		t.Fatalf("PluginMediaType = %q", mt)
	}
	pid, kk, ok := ParsePluginMediaType(string(mt))
	if !ok || pid != "audiobookshelf" || kk != "audiobooks" {
		t.Fatalf("ParsePluginMediaType(%q) = %q, %q, %v", mt, pid, kk, ok)
	}
	for _, bad := range []string{"", "movie", "plugin:", "plugin:only", "plugin:a:b:c", "plugin:a/b:c"} {
		if _, _, ok := ParsePluginMediaType(bad); ok {
			t.Fatalf("expected ParsePluginMediaType(%q) to fail", bad)
		}
	}
}

func TestSectionCollectionKeyPluginMediaType(t *testing.T) {
	base := SmartKey(42)
	musicKind := PluginMediaType("music", "albums")
	booksKind := PluginMediaType("books", "ebooks")

	musicKey := SectionCollectionKey(base, musicKind)
	booksKey := SectionCollectionKey(base, booksKind)
	movieKey := SectionCollectionKey(base, TypeMovie)

	if musicKey == base || booksKey == base || musicKey == booksKey || musicKey == movieKey {
		t.Fatalf("expected distinct section collection keys: base=%v music=%v books=%v movie=%v", base, musicKey, booksKey, movieKey)
	}
	if musicKey.IsEphemeral() || booksKey.IsEphemeral() {
		t.Fatalf("plugin section collection key must not overlap EphemeralSmartBase")
	}

	gotBase, gotKind := musicKey.CollectionSection()
	if gotBase != base || gotKind != musicKind {
		t.Fatalf("musicKey.CollectionSection() = (%v, %q), want (%v, %q)", gotBase, gotKind, base, musicKind)
	}
	gotBase, gotKind = booksKey.CollectionSection()
	if gotBase != base || gotKind != booksKind {
		t.Fatalf("booksKey.CollectionSection() = (%v, %q), want (%v, %q)", gotBase, gotKind, base, booksKind)
	}
}

func TestCollectionSpecContainsPluginLibrary(t *testing.T) {
	pluginLib := Library{
		ID:       7,
		Source:   LibraryPlugin,
		PluginID: "audiobookshelf",
		KindKey:  "audiobooks",
	}
	pluginCollLib := Library{
		ID:           9,
		Source:       LibraryCollection,
		MediaType:    "plugin:audiobookshelf:audiobooks",
		PluginID:     "audiobookshelf",
		KindKey:      "audiobooks",
		CollectionID: 42,
	}
	movieLib := Library{ID: LibraryMovies, Source: LibraryBuiltin, MediaType: TypeMovie}

	if !pluginLib.IsPluginBacked() || !pluginCollLib.IsPluginBacked() || movieLib.IsPluginBacked() {
		t.Fatalf("unexpected IsPluginBacked results")
	}
	if pluginLib.ContentKind() != "plugin:audiobookshelf:audiobooks" {
		t.Fatalf("pluginLib.ContentKind() = %q", pluginLib.ContentKind())
	}

	allSpec := CollectionSpec{MediaType: "mixed", ContentScope: []string{"all"}}
	if !allSpec.ContainsLibrary(pluginLib) || !allSpec.ContainsLibrary(pluginCollLib) || !allSpec.ContainsLibrary(movieLib) {
		t.Fatalf("expected all-scoped collection to contain plugin and movie libraries")
	}

	kindSpec := CollectionSpec{
		MediaType:    "plugin:audiobookshelf:audiobooks",
		ContentScope: []string{"plugin:audiobookshelf:audiobooks"},
	}
	if !kindSpec.ContainsLibrary(pluginLib) || !kindSpec.ContainsLibrary(pluginCollLib) || kindSpec.ContainsLibrary(movieLib) {
		t.Fatalf("expected plugin-kind collection to match only matching plugin libraries")
	}

	exactSpec := CollectionSpec{
		MediaType:    "mixed",
		ContentScope: []string{"movie", "library:7"},
	}
	if !exactSpec.ContainsLibrary(pluginLib) || exactSpec.ContainsLibrary(pluginCollLib) || !exactSpec.ContainsLibrary(movieLib) {
		t.Fatalf("expected library:7 + movie scope to match pluginLib and movieLib only")
	}
}
