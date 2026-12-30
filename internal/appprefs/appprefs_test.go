package appprefs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/braedonsaunders/ether/internal/store"
)

func TestDefaultIsValid(t *testing.T) {
	doc := Default()
	if err := doc.Validate(); err != nil {
		t.Fatal(err)
	}
	if doc != Default() {
		t.Fatalf("validating the default changed it: %+v", doc)
	}
}

func TestPatchValidatesStrictly(t *testing.T) {
	cases := map[string]string{
		"unknown field":       `{"preferredQuality":"1080p"}`,
		"wifi quality":        `{"streamingQualityWifi":"1080p"}`,
		"mobile quality":      `{"streamingQualityMobile":"720p"}`,
		"brain rot":           `{"brainRot":{"show":"corner"}}`,
		"still watching":      `{"stillWatching":4}`,
		"skip mode":           `{"skipIntro":"auto"}`,
		"credits":             `{"skipCredits":""}`,
		"wrong type":          `{"autoplayNext":"yes"}`,
		"trailing document":   `{} {}`,
		"spoilers wrong type": `{"hideSpoilers":{"names":1}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := Patch(Default(), json.RawMessage(raw))
			var invalid Invalid
			if !errors.As(err, &invalid) {
				t.Fatalf("err = %v, want Invalid", err)
			}
			if got != Default() {
				t.Fatalf("a refused change must keep the current settings, got %+v", got)
			}
		})
	}
}

func TestPatchKeepsUnchangedFields(t *testing.T) {
	current := Default()
	current.SkipCredits = "off"
	got, err := Patch(current, json.RawMessage(`{"skipIntro":"automatic","hideSpoilers":{"names":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.SkipIntro != "automatic" || got.SkipCredits != "off" || !got.HideSpoilers.Names || got.HideSpoilers.Stills {
		t.Fatalf("patched = %+v", got)
	}
}

// Streaming quality stays on each device, whatever an older build stored.
func TestStoredStreamingQualityIsLeftOut(t *testing.T) {
	ctx := context.Background()
	s := New(store.OpenTest(t))
	if _, err := s.db.ExecContext(ctx, `INSERT INTO appprefs_viewers(viewer_id,document,updated_at) VALUES(7,?,0)`,
		`{"streamingQualityWifi":"720p","streamingQualityMobile":"144p","autoplayNext":false,"stillWatching":5,"skipIntro":"off","skipCredits":"button","skipRecap":"button"}`); err != nil {
		t.Fatal(err)
	}
	doc, stored, err := s.Get(ctx, 7)
	if err != nil || !stored || doc.AutoplayNext || doc.StillWatching != 5 || doc.SkipIntro != "off" {
		t.Fatalf("read = %+v %v %v", doc, stored, err)
	}
	raw, err := json.Marshal(Reply{Settings: doc, Stored: stored})
	if err != nil || strings.Contains(string(raw), "streamingQuality") {
		t.Fatalf("given out: %s, %v", raw, err)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := New(store.OpenTest(t))
	doc, stored, err := s.Get(ctx, 7)
	if err != nil || stored || doc != Default() {
		t.Fatalf("empty get: %+v %v %v", doc, stored, err)
	}
	doc.AutoplayNext = false
	doc.StillWatching = 0
	if saved, err := s.Save(ctx, 7, json.RawMessage(`{"autoplayNext":false,"stillWatching":0}`)); err != nil || saved != doc {
		t.Fatalf("save = %+v %v, want %+v", saved, err, doc)
	}
	// A fresh Store reads the database, not this one's copy.
	got, stored, err := New(s.db).Get(ctx, 7)
	if err != nil || !stored || got != doc {
		t.Fatalf("get = %+v %v %v, want %+v", got, stored, err, doc)
	}
	var invalid Invalid
	if _, err := s.Save(ctx, 7, json.RawMessage(`{"skipRecap":"never"}`)); !errors.As(err, &invalid) {
		t.Fatalf("Save must validate, got %v", err)
	}
	if got, _, _ := New(s.db).Get(ctx, 7); got != doc {
		t.Fatalf("a refused change was stored: %+v", got)
	}
}

// Two nodes share one database, and each keeps a copy for a few seconds. A
// change made through one must not undo what the other just saved.
func TestSaveKeepsAnotherNodesChange(t *testing.T) {
	ctx := context.Background()
	first := New(store.OpenTest(t))
	second := New(first.db)
	for _, s := range []*Store{first, second} {
		if _, _, err := s.Get(ctx, 7); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.Save(ctx, 7, json.RawMessage(`{"autoplayNext":false}`)); err != nil {
		t.Fatal(err)
	}
	if doc, _, _ := second.Get(ctx, 7); !doc.AutoplayNext {
		t.Fatal("the second node has no older copy, so this proves nothing")
	}
	want := Default()
	want.AutoplayNext = false
	want.SkipIntro = "automatic"
	if got, err := second.Save(ctx, 7, json.RawMessage(`{"skipIntro":"automatic"}`)); err != nil || got != want {
		t.Fatalf("saved = %+v %v, want %+v", got, err, want)
	}
	if got, _, err := New(first.db).Get(ctx, 7); err != nil || got != want {
		t.Fatalf("stored = %+v %v, want %+v", got, err, want)
	}
}

func TestSavesAtTheSameTimeAreAllKept(t *testing.T) {
	ctx := context.Background()
	db := store.OpenTest(t)
	var wg sync.WaitGroup
	for _, change := range []string{
		`{"autoplayNext":false}`, `{"stillWatching":5}`, `{"skipIntro":"off"}`, `{"skipCredits":"off"}`,
		`{"skipRecap":"off"}`, `{"hideSpoilers":{"stills":true}}`, `{"hideSpoilers":{"names":true}}`,
	} {
		wg.Go(func() {
			if _, err := New(db).Save(ctx, 7, json.RawMessage(change)); err != nil {
				t.Errorf("%s: %v", change, err)
			}
		})
	}
	wg.Wait()
	want := Document{StillWatching: 5, SkipIntro: "off", SkipCredits: "off", SkipRecap: "off", HideSpoilers: Spoilers{Stills: true, Names: true}}
	if got, _, err := New(db).Get(ctx, 7); err != nil || got != want {
		t.Fatalf("stored = %+v %v, want %+v", got, err, want)
	}
}
