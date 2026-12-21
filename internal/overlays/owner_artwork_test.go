package overlays

import (
	"context"
	"image"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

func TestMediUXStudioSuppressesConflictingLayers(t *testing.T) {
	ctx := t.Context()
	title := &core.Title{Key: core.EpisodeKey(1, 0, 1), Type: core.TypeEpisode, StillPath: "/still.jpg"}
	cfg := Settings{Enabled: true, Vignette: VignetteDark, Canvas: &CanvasDesign{Objects: map[string]ObjectPlacement{"ratings": {Locked: true}}}}
	s := New(nil, Options{SkipTitleLayers: func(_ context.Context, key *core.Title, kind string) bool {
		return key.Key == title.Key && kind == "still"
	}})
	defer s.Close()
	report := s.inspectWithAspect(ctx, nil, title, cfg, "", true)
	skipped := map[string]string{}
	for _, layer := range report.Layers {
		if layer.State == "skipped" {
			skipped[layer.Key] = layer.Reason
		}
	}
	if len(skipped) != 2 || skipped["logo"] != "custom_artwork" || skipped["vignette"] != "custom_artwork" {
		t.Fatalf("skipped layers = %v", skipped)
	}
	output := withoutTitleLayers(cfg)
	if !output.Canvas.isHidden("logo") || !output.Canvas.isHidden("vignette") || output.Canvas.isHidden("ratings") ||
		!output.Canvas.Objects["ratings"].Locked || cfg.Canvas.isHidden("logo") || cfg.Vignette != VignetteDark {
		t.Fatalf("layer changes leaked into the saved design: %+v", output.Canvas)
	}
}

func TestStudioImportedTitleFallback(t *testing.T) {
	title := &core.Title{Type: core.TypeMovie, Title: "An unlettered poster"}
	cfg := Settings{
		ArtworkMode:  ArtworkModeTextless,
		Vignette:     VignetteDark,
		RatingLayout: RatingLayoutFrostedBar,
		Layers: &DesignLayers{
			Font:        "oswald",
			Logo:        &LogoBox{MaxWidth: .8, MaxHeight: .3},
			BottomShade: &ShadeBand{Height: .5, Opacity: 1},
			Info:        &InfoLine{Kind: "bar"},
		},
	}
	treated, label := studioTitleTreatment(cfg, title, true, false)
	if label != title.Title || treated.Layers.BottomShade == nil {
		t.Fatalf("textless treatment = %q, %+v", label, treated.Layers)
	}
	s := New(nil, Options{})
	defer s.Close()
	sprite, err := s.paintTitleLogo(label, treated.Layers)
	if err != nil || sprite == nil || alphaBounds(toRGBA(sprite)).Empty() {
		t.Fatalf("missing title lettering: %v", err)
	}
	painted := image.NewRGBA(image.Rect(0, 0, 100, 150))
	paintLogoBoxImage(painted, sprite, *treated.Layers.Logo)
	if alphaBounds(painted).Empty() {
		t.Fatal("the title box did not paint the generated title")
	}
	original, label := studioTitleTreatment(cfg, title, false, false)
	if label != "" || original.Layers.BottomShade != nil || original.Layers.Info != nil ||
		original.RatingLayout != RatingLayoutOff || cfg.Layers.BottomShade == nil {
		t.Fatalf("original artwork treatment = %q, %+v", label, original.Layers)
	}
}
