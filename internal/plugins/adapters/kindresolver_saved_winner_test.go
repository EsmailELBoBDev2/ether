package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/events"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/adapters"
	"github.com/braedonsaunders/ether/internal/resolver"
)

// savedWinnerEnv is one plugin track whose /resolve answers a single fresh
// range source, with a counter of the resolve calls and a media server that
// answers 404 for /dead.flac.
type savedWinnerEnv struct {
	h       *kindTestHarness
	kr      *adapters.KindResolver
	viewer  *core.Viewer
	item    core.KindItem
	resolve *atomic.Int32
}

type savedWinnerPriorityFixture struct {
	order      []string
	onSavedGET func()
	resolve    func(context.Context) (plugins.Response, error)
}

func TestKindStereoOptInAcrossVersionsAndSavedWinner(t *testing.T) {
	env := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{
		resolve: func(context.Context) (plugins.Response, error) {
			return plugins.Response{Status: 200, Body: json.RawMessage(
				`{"sources":[{"id":"stereo","label":"Concert.3D.HSBS.1080p","pattern":"range","mime":"video/mp4","url":"https://media.example/stereo.mp4"}]}`)}, nil
		},
	})
	ctx := t.Context()
	accept := []string{"range"}
	item := env.item
	item.AllowStereo = true
	if _, err := env.h.items.UpsertItems(ctx, item.Ref.Plugin(), item.Ref.Kind(), []core.KindItem{item}); err != nil {
		t.Fatal(err)
	}
	checkVersions := func(ctx context.Context, playable bool) string {
		t.Helper()
		got, err := env.kr.KindVersions(ctx, env.viewer, item.Key, accept, true)
		if err != nil || len(got) != 2 || !got[0].Auto ||
			(got[0].Availability != core.VersionUnavailable) != playable || got[1].Release.Info.Stereo3D != "HSBS" {
			t.Fatalf("versions = %+v, %v", got, err)
		}
		return got[1].Release.ID
	}
	checkVersions(ctx, true)
	for range 2 {
		media, err := env.kr.OpenKind(ctx, env.viewer, item.Key, accept)
		if err != nil {
			t.Fatal(err)
		}
		_ = media.Closer.Close()
		if media.Release.Info.Stereo3D != "HSBS" {
			t.Fatalf("opened release = %+v", media.Release)
		}
	}
	if calls := env.resolve.Load(); calls != 1 {
		t.Fatalf("resolve calls = %d, want the cached winner", calls)
	}
	flat := core.WithKindStereoPolicy(ctx, core.KindStereoPolicy{Mode: core.ThreeDOff, ProfileSelected: true})
	checkVersions(flat, false)
	if media, err := env.kr.OpenKind(flat, env.viewer, item.Key, accept); err == nil {
		_ = media.Closer.Close()
		t.Fatal("profile with 3D off opened a stereo source automatically")
	}
	item.AllowStereo = false
	if _, err := env.h.items.UpsertItems(ctx, item.Ref.Plugin(), item.Ref.Kind(), []core.KindItem{item}); err != nil {
		t.Fatal(err)
	}
	sourceID := checkVersions(ctx, false)
	media, err := env.kr.OpenKindSource(flat, env.viewer, item.Key, sourceID, accept)
	if err != nil {
		t.Fatalf("manual stereo selection: %v", err)
	}
	_ = media.Closer.Close()
}

func TestKindResolveStereoOptInAcrossVersionsAndSavedWinner(t *testing.T) {
	env := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{
		resolve: func(context.Context) (plugins.Response, error) {
			return plugins.Response{Status: 200, Body: json.RawMessage(
				`{"allowStereo":true,"sources":[{"id":"stereo","label":"Concert.3D.HSBS.1080p","pattern":"range","mime":"video/mp4","url":"https://media.example/stereo.mp4"}]}`)}, nil
		},
	})
	ctx := t.Context()
	accept := []string{"range"}
	versions, err := env.kr.KindVersions(ctx, env.viewer, env.item.Key, accept, true)
	if err != nil || len(versions) != 2 || !versions[0].Auto || versions[0].Availability == core.VersionUnavailable {
		t.Fatalf("resolver-opted automatic version = %+v, %v", versions, err)
	}
	for range 2 {
		media, err := env.kr.OpenKind(ctx, env.viewer, env.item.Key, accept)
		if err != nil {
			t.Fatal(err)
		}
		_ = media.Closer.Close()
		if !media.Release.KindAllowStereo || media.Release.Info.Stereo3D != "HSBS" {
			t.Fatalf("opened release = %+v", media.Release)
		}
	}
	if calls := env.resolve.Load(); calls != 1 {
		t.Fatalf("resolve calls = %d, want the cached winner", calls)
	}
	if env.item.AllowStereo {
		t.Fatal("resolve-time opt-in changed the catalog item")
	}
}

func TestFreshSameIDResolveRevokesSavedStereoOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		keep       bool
	}{
		{name: "omitted"},
		{name: "false", flag: `"allowStereo":false,`},
		{name: "unchanged", flag: `"allowStereo":true,`, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{
				resolve: func(context.Context) (plugins.Response, error) {
					return plugins.Response{Status: 200, Body: json.RawMessage(
						`{` + tc.flag + `"sources":[{"id":"stereo","label":"Concert.3D.HSBS.1080p","pattern":"range","mime":"video/mp4","url":"https://media.example/fresh.mp4"}]}`)}, nil
				},
			})
			ctx := t.Context()
			saved := core.PlayableSource{ID: "stereo", Label: "Concert.3D.HSBS.1080p", MIME: "video/mp4",
				Pattern: "range", URL: "https://media.example/saved.mp4", ResolveAllowStereo: true}
			env.save(t, saved)
			versions, err := env.kr.KindVersions(ctx, env.viewer, env.item.Key, []string{"range"}, true)
			if err != nil || len(versions) != 2 || env.resolve.Load() != 1 ||
				(versions[0].Availability != core.VersionUnavailable) != tc.keep {
				t.Fatalf("fresh versions = %+v, resolve calls=%d, err=%v", versions, env.resolve.Load(), err)
			}
			winner, ok, _, err := env.h.items.GetPartResolutionForOpen(ctx, env.item.Ref, nil)
			if err != nil || ok != tc.keep || ok && (winner.URL != saved.URL || !winner.ResolveAllowStereo) {
				t.Fatalf("saved winner = %+v, present=%v, err=%v", winner, ok, err)
			}
			media, err := env.kr.OpenKind(ctx, env.viewer, env.item.Key, []string{"range"})
			if tc.keep {
				if err != nil || media == nil {
					t.Fatalf("unchanged winner could not open: %v", err)
				}
				defer media.Closer.Close()
				if !media.Release.KindAllowStereo {
					t.Fatal("unchanged winner lost its opt-in")
				}
			} else {
				if media != nil {
					_ = media.Closer.Close()
					t.Fatal("opened a stereo winner after the opt-in was revoked")
				}
				if !errors.Is(err, core.ErrNotAvailable) {
					t.Fatalf("revoked stereo winner needs manual selection: %v", err)
				}
			}
		})
	}
}

func TestUnlistedKindPreservesStateAndFiltersDiscovery(t *testing.T) {
	env := newSavedWinnerEnv(t, nil)
	ctx := t.Context()
	h := env.h
	track := env.item
	plugin, kind := track.Ref.Plugin(), track.Ref.Kind()
	lib, err := h.libs.ByPluginKind(ctx, plugin, kind)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.state.Rate(ctx, env.viewer.ID, track.Key, 8); err != nil {
		t.Fatal(err)
	}
	album, _, err := h.items.GetByExternal(ctx, plugin, kind, "alb")
	if err != nil {
		t.Fatal(err)
	}
	album.Fields = map[string]json.RawMessage{"genre": json.RawMessage(`"Hidden"`)}
	album.ETag = "same-etag"
	track.Fields = map[string]json.RawMessage{"genre": json.RawMessage(`"Hidden"`)}
	if _, err := h.items.UpsertItems(ctx, plugin, kind, []core.KindItem{
		album, track,
		{ID: "visible", Level: "album", Title: "Visible album", Fields: map[string]json.RawMessage{"genre": json.RawMessage(`"Visible"`)}},
	}); err != nil {
		t.Fatal(err)
	}
	album.Hidden = true
	undo, err := h.items.KindUpsertWithUndo(ctx, plugin, kind, []core.KindItem{album}, true)
	if err != nil || len(undo.Previous) != 1 || undo.Previous[0].Hidden {
		t.Fatalf("same-ETag hide did not capture the listed item: %+v, %v", undo, err)
	}
	page, err := h.catalog.Browse(ctx, lib, frontend.ItemQuery{}, "", 10)
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Title != "Visible album" {
		t.Fatalf("built-in browse = %+v, %v", page, err)
	}
	children, err := h.catalog.Children(ctx, album.Key, false, "", 10)
	if err != nil || children.Total != 0 || len(children.Items) != 0 {
		t.Fatalf("unlisted descendants = %+v, %v", children, err)
	}
	hits, err := h.catalog.Search(ctx, lib, "Track", frontend.ItemQuery{}, 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("built-in search = %+v, %v", hits, err)
	}
	buckets, err := h.catalog.FacetBuckets(ctx, lib, "genre")
	if err != nil || len(buckets) != 1 || buckets[0].ID != "Visible" || buckets[0].Count != 1 {
		t.Fatalf("visible facet counts = %+v, %v", buckets, err)
	}
	raw, err := h.items.KindItems(ctx, plugin, kind, "", 10)
	if err != nil || len(raw.Items) != 3 || !raw.Items[0].Hidden || raw.Items[0].Key != album.Key {
		t.Fatalf("raw items = %+v, %v", raw, err)
	}
	if _, err := h.catalog.Item(ctx, track.Key); err != nil {
		t.Fatalf("direct lookup: %v", err)
	}
	views, err := h.catalog.ItemsMany(core.WithPluginDiscovery(ctx), []core.RatingKey{track.Key})
	if err != nil || len(views) > 0 {
		t.Fatalf("discovery view lookup = %+v, %v", views, err)
	}
	media, err := env.kr.OpenKind(ctx, env.viewer, track.Key, nil)
	if err != nil {
		t.Fatalf("direct playback: %v", err)
	}
	_ = media.Closer.Close()
	if _, err := h.items.UpsertItems(ctx, plugin, kind, undo.Previous); err != nil {
		t.Fatal(err)
	}
	children, err = h.catalog.Children(ctx, album.Key, false, "", 10)
	if err != nil || children.Total != 1 || len(children.Items) != 1 || children.Items[0].Key != track.Key {
		t.Fatalf("relisted descendants = %+v, %v", children, err)
	}
	watch, err := h.state.Get(ctx, env.viewer.ID, track.Key)
	if err != nil || watch.UserRating != 8 {
		t.Fatalf("viewer state = %+v, %v", watch, err)
	}
}

func newSavedWinnerEnv(t *testing.T, deps func(*adapters.KindResolverDeps), fixtures ...savedWinnerPriorityFixture) *savedWinnerEnv {
	t.Helper()
	var fixture savedWinnerPriorityFixture
	if len(fixtures) > 0 {
		fixture = fixtures[0]
	}
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dead.flac" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/saved.flac" && fixture.onSavedGET != nil {
			fixture.onSavedGET()
		}
		w.Header().Set("Content-Type", "audio/flac")
		http.ServeContent(w, r, "t.flac", time.Unix(1_700_000_000, 0), bytes.NewReader([]byte("audio:"+r.URL.Path)))
	}))
	t.Cleanup(mediaSrv.Close)
	httpClient := &http.Client{Transport: hostRewriteTransport{target: mediaSrv.URL, base: mediaSrv.Client().Transport}}
	h := newKindTestHarness(t, 0, httpClient)
	ctx := context.Background()
	calls := &atomic.Int32{}
	h.rt.callContext = func(ctx context.Context, req plugins.Request) (plugins.Response, error) {
		switch req.Path {
		case "/ether/health":
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"status":"ok"}`)}, nil
		case "/ether/v1/kinds/recordings/resolve":
			calls.Add(1)
			if fixture.resolve != nil {
				return fixture.resolve(ctx)
			}
			return plugins.Response{Status: 200, Body: json.RawMessage(
				`{"sources":[{"id":"fresh","pattern":"range","mime":"audio/flac","url":"https://media.example/fresh.flac"}]}`)}, nil
		case "/ether/configure":
			return plugins.Response{Status: http.StatusOK, Body: json.RawMessage(`{}`)}, nil
		default:
			return plugins.Response{Status: 200, Body: json.RawMessage(`{"items":[]}`)}, nil
		}
	}
	const pluginID = "community.example.saved"
	decl := recordingsKindDecl(true)
	decl["sync"] = map[string]any{"mode": "push"}
	manifest := map[string]any{
		"id": pluginID, "version": "1.0.0", "name": "Saved",
		"ether": map[string]any{
			"protocol":     1,
			"kind":         "content",
			"summary":      "Saved winner resolver",
			"runtime":      map[string]any{"kind": "hosted", "entry": "dist/plugin.js"},
			"capabilities": []string{"catalog_provider", "kind_resolver"},
			"permissions":  map[string]any{"network": []string{"media.example"}},
			"strings":      map[string]any{"en": "i18n/en.json"},
			"contributes":  map[string]any{"mediaKinds": []map[string]any{decl}},
		},
	}
	if fixture.order != nil {
		manifest["ether"].(map[string]any)["settings"] = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"playbackSources": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "default": fixture.order,
				},
			},
		}
	}
	installStudioManifest(t, h.mgr, manifest, map[string][]byte{"i18n/en.json": []byte(`{"lib_name":"Saved"}`)})
	if _, err := h.mgr.HostFor(pluginID).KindUpsert(ctx, "recordings", []core.KindItem{
		{ID: "alb", Level: "album", Title: "Album"},
		{ID: "t1", Level: "track", ParentID: "alb", Index: 1, Title: "Track", Playable: true},
	}); err != nil {
		t.Fatalf("KindUpsert: %v", err)
	}
	d := adapters.KindResolverDeps{
		Manager: h.mgr, Libraries: h.libs, Items: h.items, Blobs: h.blobs, Catalog: h.catalog,
		HTTP: httpClient, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if deps != nil {
		deps(&d)
	}
	kr := adapters.NewKindResolver(d)
	t.Cleanup(kr.Close)
	item, _, err := h.items.GetByExternal(ctx, pluginID, "recordings", "t1")
	if err != nil {
		t.Fatal(err)
	}
	return &savedWinnerEnv{h: h, kr: kr, viewer: &core.Viewer{ID: 1, IsOwner: true}, item: item, resolve: calls}
}

func (e *savedWinnerEnv) save(t *testing.T, src core.PlayableSource) {
	t.Helper()
	if err := e.h.items.SavePartResolution(context.Background(), e.item.Ref, nil, src); err != nil {
		t.Fatal(err)
	}
}

// play is the Plex part path: await, then open with the prepared context.
func (e *savedWinnerEnv) play(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, err := e.kr.AwaitKindSource(ctx, e.viewer, e.item.Key, nil)
	if err != nil {
		t.Fatalf("AwaitKindSource: %v", err)
	}
	media, err := e.kr.OpenKind(prepared, e.viewer, e.item.Key, nil)
	if err != nil {
		t.Fatalf("OpenKind: %v", err)
	}
	defer media.Closer.Close()
	b, err := io.ReadAll(io.NewSectionReader(media.ReaderAt, 0, media.Size))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *savedWinnerEnv) savedID(t *testing.T) string {
	t.Helper()
	src, ok, _, err := e.h.items.GetPartResolutionForOpen(context.Background(), e.item.Ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return src.ID
}

func rangeSource(id, path string) core.PlayableSource {
	return core.PlayableSource{ID: id, Pattern: "range", MIME: "audio/flac", URL: "https://media.example" + path}
}

func TestAwaitKindSourceSkipsResolveForSavedWinner(t *testing.T) {
	e := newSavedWinnerEnv(t, nil)
	e.save(t, rangeSource("saved", "/saved.flac"))
	if got := e.play(t); got != "audio:/saved.flac" {
		t.Fatalf("played %q, want the saved winner", got)
	}
	if n := e.resolve.Load(); n != 0 {
		t.Fatalf("plugin resolve calls = %d, want 0", n)
	}
}

func TestAwaitKindSourceResolvesWhenSavedWinnerExpired(t *testing.T) {
	e := newSavedWinnerEnv(t, nil)
	src := rangeSource("saved", "/saved.flac")
	src.ExpiresAt = 1
	e.save(t, src)
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q, want the fresh source after expiry", got)
	}
}

func TestAwaitKindSourceResolvesWhenSavedWinnerBacksOff(t *testing.T) {
	e := newSavedWinnerEnv(t, func(d *adapters.KindResolverDeps) { d.UsenetServing = func() bool { return false } })
	e.save(t, core.PlayableSource{ID: "nzb", Pattern: "nzb", MIME: "audio/flac",
		URL: "https://idx.example/a.nzb"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.kr.AwaitKindSource(ctx, e.viewer, e.item.Key, nil); err != nil {
		t.Fatalf("AwaitKindSource: %v", err)
	}
	if n := e.resolve.Load(); n == 0 {
		t.Fatal("backing-off winner: the plugin was not asked")
	}
}

func TestSavedWinnerOpenFailureFallsBackToFreshResolve(t *testing.T) {
	e := newSavedWinnerEnv(t, nil)
	e.save(t, rangeSource("dead", "/dead.flac"))
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q, want the fresh source after the saved one failed", got)
	}
	if n := e.resolve.Load(); n == 0 {
		t.Fatal("failed winner: the plugin was not asked")
	}
	if id := e.savedID(t); id != "fresh" {
		t.Fatalf("saved winner = %q, want fresh", id)
	}
}

func TestAwaitKindSourceResolvesWithoutSavedWinner(t *testing.T) {
	e := newSavedWinnerEnv(t, nil)
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q, want the fresh source", got)
	}
}

// S4: an expired winner that cannot be reused is not revived by the resolve
// that ran when the plugin's answer no longer offers it.
func TestResolveDropsExpiredWinnerTheAnswerOmits(t *testing.T) {
	e := newSavedWinnerEnv(t, nil)
	src := rangeSource("old", "/old.flac")
	src.ExpiresAt = 1
	e.save(t, src)
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q, want the fresh source, not the omitted old winner", got)
	}
	if n := e.resolve.Load(); n == 0 {
		t.Fatal("expired winner: the plugin was not asked")
	}
}

func TestSavedWinnerYieldsToRecoveredPreferredSource(t *testing.T) {
	savedStarted := make(chan struct{}, 1)
	e := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{
		order: []string{"fresh", "saved"},
		onSavedGET: func() {
			select {
			case savedStarted <- struct{}{}:
			default:
			}
		},
		resolve: func(ctx context.Context) (plugins.Response, error) {
			// The preferred provider answers only once fallback preparation
			// is underway. Serial preflight cannot pass this assertion.
			select {
			case <-savedStarted:
				return plugins.Response{Status: http.StatusOK, Body: json.RawMessage(
					`{"sources":[{"id":"fresh","pattern":"range","mime":"audio/flac","url":"https://media.example/fresh.flac"}]}`)}, nil
			case <-ctx.Done():
				return plugins.Response{}, ctx.Err()
			}
		},
	})
	e.save(t, rangeSource("saved", "/saved.flac"))
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q, want preferred source", got)
	}
	if id := e.savedID(t); id != "fresh" {
		t.Fatalf("saved winner = %q, want fresh", id)
	}
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("replay = %q, want preferred source", got)
	}
	if n := e.resolve.Load(); n != 1 {
		t.Fatalf("plugin resolve calls = %d, want 1", n)
	}
}

func TestSavedWinnerSurvivesPriorityProbeMiss(t *testing.T) {
	e := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{
		order: []string{"fresh", "saved"},
		resolve: func(context.Context) (plugins.Response, error) {
			return plugins.Response{Status: http.StatusNotFound}, nil
		},
	})
	e.save(t, rangeSource("saved", "/saved.flac"))
	for play := 1; play <= 2; play++ {
		if got := e.play(t); got != "audio:/saved.flac" {
			t.Fatalf("play %d = %q, want saved fallback", play, got)
		}
		if id := e.savedID(t); id != "saved" {
			t.Fatalf("saved winner after play %d = %q, want saved", play, id)
		}
	}
	if n := e.resolve.Load(); n != 2 {
		t.Fatalf("plugin resolve calls = %d, want 2", n)
	}
}

func TestPluginSourceOrderChangeInvalidatesSavedWinners(t *testing.T) {
	e := newSavedWinnerEnv(t, nil, savedWinnerPriorityFixture{order: []string{"saved", "fresh"}})
	e.save(t, rangeSource("saved", "/saved.flac"))
	ctx := context.Background()
	part := 0
	other := core.NewItemRef("community.example.other", "recordings", "t1")
	for _, ref := range []core.ItemRef{e.item.Ref, other} {
		if err := e.h.items.SavePartResolution(ctx, ref, &part, rangeSource("saved", "/saved.flac")); err != nil {
			t.Fatal(err)
		}
	}
	for _, order := range [][]string{{"saved", "fresh"}, {"fresh", "saved"}} {
		fields, err := e.h.mgr.Configure(ctx, e.item.Ref.Plugin(), map[string]any{"playbackSources": []any{order[0], order[1]}})
		if err != nil || len(fields) != 0 {
			t.Fatalf("Configure(%v): fields=%v, err=%v", order, fields, err)
		}
		want := ""
		if order[0] == "saved" {
			want = "saved"
		}
		if id := e.savedID(t); id != want {
			t.Fatalf("saved winner after Configure(%v) = %q, want %q", order, id, want)
		}
	}
	if _, found, err := e.h.items.GetPartResolution(ctx, e.item.Ref, &part); found || err != nil {
		t.Fatalf("part winner after reordering: found=%v, err=%v", found, err)
	}
	if _, found, err := e.h.items.GetPartResolution(ctx, other, &part); !found || err != nil {
		t.Fatalf("unrelated plugin's winner: found=%v, err=%v", found, err)
	}
	if got := e.play(t); got != "audio:/fresh.flac" {
		t.Fatalf("played %q after reordering, want fresh source", got)
	}
}

func TestSavedWinnerSurvivesPriorityProbeDeadline(t *testing.T) {
	e := newSavedWinnerEnv(t, func(d *adapters.KindResolverDeps) {
		d.CandidateOpenTimeout = 2 * time.Second
	}, savedWinnerPriorityFixture{
		order: []string{"fresh", "saved"},
		resolve: func(ctx context.Context) (plugins.Response, error) {
			<-ctx.Done()
			return plugins.Response{}, ctx.Err()
		},
	})
	e.save(t, rangeSource("saved", "/saved.flac"))
	if got := e.play(t); got != "audio:/saved.flac" {
		t.Fatalf("played %q, want saved fallback", got)
	}
	if n := e.resolve.Load(); n != 1 {
		t.Fatalf("plugin resolve calls = %d, want 1", n)
	}
	if id := e.savedID(t); id != "saved" {
		t.Fatalf("saved winner = %q, want saved", id)
	}
}

func TestSuccessfulPluginFallbackRecordsSkipReason(t *testing.T) {
	for _, tc := range []struct {
		name       string
		saved      bool
		diagnostic string
	}{
		{"fresh resolve", false, `"skipReason":"First source unavailable until 18:05. See https://media.example/private"`},
		{"saved fallback", true, `"debug":{"reason":"First source unavailable until 18:05. See https://media.example/private"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := resolver.New(nil, nil, nil, config.Defaults(""), resolver.Options{})
			t.Cleanup(func() { _ = history.Close() })
			e := newSavedWinnerEnv(t, func(deps *adapters.KindResolverDeps) {
				deps.Resolver = history
			}, savedWinnerPriorityFixture{
				order: []string{"fresh", "saved"},
				resolve: func(context.Context) (plugins.Response, error) {
					return plugins.Response{Status: http.StatusOK, Body: json.RawMessage(
						`{"sources":[{"id":"saved","pattern":"range","mime":"audio/flac","url":"https://media.example/saved.flac"}],` + tc.diagnostic + `}`)}, nil
				},
			})
			if tc.saved {
				e.save(t, rangeSource("saved", "/saved.flac"))
			}
			if got := e.play(t); got != "audio:/saved.flac" {
				t.Fatalf("played %q, want fallback", got)
			}
			ctx := context.Background()
			rows, _, err := history.History(ctx, resolver.HistoryFilter{TitleKey: e.item.Key})
			const want = "First source unavailable until 18:05. See [url]"
			if err != nil || len(rows) != 1 || rows[0].PlaybackReason != want || rows[0].Error != "" || rows[0].ReleaseID == "" {
				t.Fatalf("history should show a successful fallback and its reason: %+v, err=%v", rows, err)
			}
			entry, err := history.HistoryEntry(ctx, rows[0].ID)
			if err != nil || entry.Trace == nil || entry.Trace.PlaybackReason != want {
				t.Fatalf("trace should show the redacted reason: %+v, err=%v", entry.Trace, err)
			}
		})
	}
}

func TestFailedPluginOpenNamesSourcesInConsoleOnly(t *testing.T) {
	history := resolver.New(nil, nil, nil, config.Defaults(""), resolver.Options{})
	t.Cleanup(func() { _ = history.Close() })
	e := newSavedWinnerEnv(t, func(deps *adapters.KindResolverDeps) {
		deps.Resolver = history
	}, savedWinnerPriorityFixture{
		resolve: func(context.Context) (plugins.Response, error) {
			return plugins.Response{Status: http.StatusOK, Body: json.RawMessage(`{"sources":[
				{"id":"primary","label":"First library","pattern":"range","mime":"audio/flac","url":"https://media.example/dead.flac"},
				{"id":"alternate","label":"Second library https://owner:private@media.example","pattern":"range","mime":"audio/flac","url":"https://media.example/dead.flac"}
			]}`)}, nil
		},
	})
	ctx := t.Context()
	prepared, err := e.kr.AwaitKindSource(ctx, e.viewer, e.item.Key, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.kr.OpenKind(prepared, e.viewer, e.item.Key, nil)
	if !errors.Is(err, core.ErrSourceUnavailable) {
		t.Fatalf("open error = %v, want the existing unavailable classification", err)
	}
	if strings.Contains(err.Error(), "First library") || strings.Contains(err.Error(), "file not found") {
		t.Fatalf("public open error contains the console reason: %v", err)
	}
	const want = "First library: file not found · Second library [url]: file not found"
	if got := events.PlaybackConsoleReason(err); got != want {
		t.Fatalf("console reason = %q, want %q", got, want)
	}
	rows, _, readErr := history.History(ctx, resolver.HistoryFilter{TitleKey: e.item.Key})
	if readErr != nil || len(rows) != 1 || rows[0].PlaybackReason != want || rows[0].ReleaseID != "" {
		t.Fatalf("failed open trace = %+v, err=%v", rows, readErr)
	}
}
