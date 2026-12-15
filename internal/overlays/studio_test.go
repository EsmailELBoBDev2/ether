package overlays

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type studioFakeImages struct {
	poster []byte
	logo   []byte
	paths  []string
}

func (f *studioFakeImages) Get(_ context.Context, path string, _ int) ([]byte, string, error) {
	f.paths = append(f.paths, path)
	if strings.Contains(path, "logo") && len(f.logo) > 0 {
		return f.logo, "image/png", nil
	}
	return f.poster, "image/jpeg", nil
}

func makeTestPosterJPEG(t *testing.T, w, h int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestLogoPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, image.Rect(10, 10, w-10, h-10), image.NewUniform(color.RGBA{255, 255, 255, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStudioPresetsCatalogAndEndpoint(t *testing.T) {
	presets := Presets()
	if len(presets) < 8 {
		t.Fatalf("expected at least 8 curated presets, got %d", len(presets))
	}
	seen := make(map[string]bool, len(presets))
	for _, p := range presets {
		if p.ID == "" || p.Name == "" {
			t.Fatalf("preset missing id or name: %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate preset id: %s", p.ID)
		}
		seen[p.ID] = true
		applied, ok := ApplyPreset(Settings{}, p.ID)
		if !ok {
			t.Fatalf("ApplyPreset(%q) returned false", p.ID)
		}
		if err := validateSettings(applied); err != nil {
			t.Fatalf("preset %q invalid: %v", p.ID, err)
		}
	}

	s := New(nil, Options{})
	w := httptest.NewRecorder()
	s.Router(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/presets", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /presets = %d %s", w.Code, w.Body.String())
	}
	var payload struct {
		Presets []Preset `json:"presets"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || len(payload.Presets) != len(presets) {
		t.Fatalf("unexpected /presets payload: len=%d err=%v", len(payload.Presets), err)
	}
}

func TestStudioValidationRejectsInvalidFieldsAndRules(t *testing.T) {
	s := New(nil, Options{})
	router := s.Router(nil, nil)
	badPayloads := []string{
		`{"artworkMode":"ocr"}`,
		`{"logoSize":"giant"}`,
		`{"vignette":"rainbow"}`,
		`{"ratingLayout":"marquee"}`,
		`{"ratingPalette":"neon"}`,
		`{"ribbonShape":"star"}`,
		`{"ribbonFinish":"gloss"}`,
		`{"qualityStyle":"banner"}`,
		`{"rules":[{"id":"r1"}]}`,
		`{"rules":[{"id":"r1","client":"kodi"}]}`,
		`{"rules":[{"id":"r1","library":"Kids","preset":"does_not_exist"}]}`,
		`{"rules":[{"id":"dup","library":"Kids"},{"id":"dup","client":"stremio"}]}`,
	}
	for _, body := range badPayloads {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d: %s", body, w.Code, w.Body.String())
		}
	}
}

func TestStudioRuleSpecificityAndScopedVersionInvalidation(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	base, _ := ApplyPreset(Settings{}, "frosted_notch")
	base.Rules = []StyleRule{
		{ID: "client-stremio", Client: "stremio", Preset: "tinted_sash"},
		{ID: "lib-kids", Library: "Kids", Preset: "clean_posters"},
		{ID: "both", Library: "TV Shows", Client: "mediabrowser", Preset: "scorebar_notch"},
	}

	if err := validateSettings(base); err != nil {
		t.Fatalf("valid rules rejected: %v", err)
	}
	if got := ResolveSettings(base, "Movies", "plex"); got.RatingLayout != RatingLayoutFrostedBar {
		t.Fatalf("unmatched scope got %q, want frosted_bar", got.RatingLayout)
	}
	if got := ResolveSettings(base, "Movies", "stremio"); got.RatingLayout != RatingLayoutMinimalist || got.RibbonShape != RibbonShapeSash {
		t.Fatalf("client rule got layout=%q ribbon=%q", got.RatingLayout, got.RibbonShape)
	}
	if got := ResolveSettings(base, "Kids", "stremio"); got.RatingLayout != RatingLayoutOff {
		t.Fatalf("library rule must beat client-only rule, got layout=%q", got.RatingLayout)
	}
	if got := ResolveSettings(base, "TV Shows", "mediabrowser"); got.RatingLayout != RatingLayoutScoreBar {
		t.Fatalf("library+client rule must win, got layout=%q", got.RatingLayout)
	}

	s := New(db, Options{
		Facts: func(context.Context, *core.User, *core.Title) Facts {
			return Facts{NewSeason: true, Width: 3840, Height: 2160, HDR: true}
		},
	})
	if err := s.SaveSettings(ctx, base); err != nil {
		t.Fatal(err)
	}
	title := &core.Title{Key: core.ShowKey(42), Type: core.TypeShow, PosterPath: "/poster.jpg", Rating: 8.6, VoteCount: 1000, Year: 2024}
	vDefault := s.Version(ctx, nil, title, "en")
	vKids := s.Version(WithScope(ctx, "Kids", "plex"), nil, title, "en")
	vStremio := s.Version(WithScope(ctx, "Movies", "stremio"), nil, title, "en")
	if vDefault == vKids || vDefault == vStremio || vKids == vStremio {
		t.Fatalf("scoped versions must differ: default=%s kids=%s stremio=%s", vDefault, vKids, vStremio)
	}
}

func TestStudioRenderModesAndClearlogoComposite(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	posterBytes := makeTestPosterJPEG(t, 500, 750, color.RGBA{45, 72, 105, 255})
	logoBytes := makeTestLogoPNG(t, 280, 90)
	images := &studioFakeImages{poster: posterBytes, logo: logoBytes}

	s := New(db, Options{
		Images: images,
		Facts: func(context.Context, *core.User, *core.Title) Facts {
			return Facts{NewSeason: true, Width: 3840, Height: 2160, DolbyVision: true, Atmos: true}
		},
	})

	title := &core.Title{
		Key:           core.ShowKey(7),
		Type:          core.TypeShow,
		PosterPath:    "/poster.jpg",
		LogoPath:      "/logo.png",
		Year:          2025,
		Runtime:       48 * time.Minute,
		ContentRating: "TV-MA",
		Rating:        8.7,
		VoteCount:     500,
	}

	rendered := make(map[string][]byte)
	for _, id := range []string{"frosted_notch", "tinted_sash", "scorebar_notch", "clean_sash", "original_min"} {
		cfg, ok := ApplyPreset(Settings{}, id)
		if !ok {
			t.Fatalf("missing preset %s", id)
		}
		if err := s.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
		out, ct, err := s.Poster(ctx, nil, title, "en")
		if err != nil || ct != "image/jpeg" {
			t.Fatalf("render %s failed: ct=%q err=%v", id, ct, err)
		}
		if bytes.Equal(out, posterBytes) {
			t.Fatalf("preset %s did not composite poster", id)
		}
		img, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil || img.Bounds().Dx() != 500 || img.Bounds().Dy() != 750 {
			t.Fatalf("preset %s invalid output dimensions: %v", id, err)
		}
		rendered[id] = out
	}
	if bytes.Equal(rendered["frosted_notch"], rendered["tinted_sash"]) {
		t.Fatal("frosted_notch and tinted_sash rendered identical pixels")
	}
	if bytes.Equal(rendered["frosted_notch"], rendered["scorebar_notch"]) {
		t.Fatal("frosted_notch and scorebar_notch rendered identical pixels")
	}

	// Landscape 16:9 rendering path must also succeed cleanly.
	widePoster := makeTestPosterJPEG(t, 960, 540, color.RGBA{30, 50, 75, 255})
	images.poster = widePoster
	cfg, _ := ApplyPreset(Settings{}, "frosted_notch")
	cfg.Landscape = true
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	wideOut, _, err := s.PosterSized(ctx, nil, title, "en", 960)
	if err != nil {
		t.Fatalf("landscape render failed: %v", err)
	}
	wideImg, err := jpeg.Decode(bytes.NewReader(wideOut))
	if err != nil || wideImg.Bounds().Dx() != 960 || wideImg.Bounds().Dy() != 540 {
		t.Fatalf("landscape dimensions mismatch: %v", err)
	}
}

func TestStudioTextlessPreferenceAndTruthfulFacts(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	s := New(db, Options{
		Facts: func(context.Context, *core.User, *core.Title) Facts {
			return Facts{} // Unplayed: quality tokens MUST stay empty.
		},
	})
	cfg, _ := ApplyPreset(Settings{}, "frosted_notch")
	cfg.Localize = true
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	title := &core.Title{
		Key:        core.MovieKey(99),
		Type:       core.TypeMovie,
		PosterPath: "/default.jpg",
		LogoPath:   "/logo.png",
		Year:       2024,
	}
	if err := s.SaveArtwork(ctx, title.Key, Artwork{
		Posters: []Variant{
			{Path: "/en.jpg", Language: "en"},
			{Path: "/textless.jpg", Language: ""},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Textless mode with a clearlogo selects the language-less poster.
	poster, _ := s.Paths(ctx, nil, title, "en")
	if poster != "/textless.jpg" {
		t.Fatalf("textless mode selected %q, want /textless.jpg", poster)
	}

	// Without a clearlogo, falls back to localized poster so title text isn't lost.
	noLogo := *title
	noLogo.LogoPath = ""
	poster, _ = s.Paths(ctx, nil, &noLogo, "en")
	if poster != "/en.jpg" {
		t.Fatalf("without clearlogo selected %q, want /en.jpg", poster)
	}

	// Truthful quality invariant: unobserved playback emits zero quality tokens.
	report, err := s.Inspect(ctx, nil, title)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Elements.QualityTokens) != 0 {
		t.Fatalf("fabricated quality tokens for unplayed title: %+v", report.Elements.QualityTokens)
	}
}
