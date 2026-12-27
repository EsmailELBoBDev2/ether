package appprefs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
	if _, err := s.Put(ctx, 7, doc); err != nil {
		t.Fatal(err)
	}
	// A fresh Store reads the database, not this one's copy.
	got, stored, err := New(s.db).Get(ctx, 7)
	if err != nil || !stored || got != doc {
		t.Fatalf("get = %+v %v %v, want %+v", got, stored, err, doc)
	}
	bad := doc
	bad.SkipRecap = "never"
	if _, err := s.Put(ctx, 7, bad); err == nil {
		t.Fatal("Put must validate")
	}
	if got, _, _ := s.Get(ctx, 7); got != doc {
		t.Fatalf("a refused Put changed the stored settings: %+v", got)
	}
}
