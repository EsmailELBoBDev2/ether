package overlays

import (
	"context"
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
