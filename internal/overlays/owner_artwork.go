package overlays

import (
	"context"
	"maps"

	"github.com/braedonsaunders/ether/internal/core"
)

func studioArtworkKind(t *core.Title, landscape bool) string {
	if t.Type == core.TypeEpisode {
		return "still"
	}
	if landscape {
		return "backdrop"
	}
	return "poster"
}

func (s *Service) ownerArtwork(ctx context.Context, t *core.Title, kind string) ([]byte, string, error) {
	if s.o.OwnerArtwork == nil {
		return nil, "", core.ErrNotFound
	}
	return s.o.OwnerArtwork(ctx, t, kind)
}

func (s *Service) skipTitleLayers(ctx context.Context, t *core.Title, kind string) bool {
	return s.o.SkipTitleLayers != nil && s.o.SkipTitleLayers(ctx, t, kind)
}

func withoutTitleLayers(cfg Settings) Settings {
	cfg.Vignette = ""
	if cfg.Canvas != nil {
		design := *cfg.Canvas
		design.Objects = maps.Clone(design.Objects)
		if design.Objects == nil {
			design.Objects = make(map[string]ObjectPlacement)
		}
		for _, id := range []string{"logo", "vignette"} {
			object := design.Objects[id]
			object.Hidden = true
			design.Objects[id] = object
		}
		cfg.Canvas = &design
	}
	return cfg
}

func (s *Service) stillPath(ctx context.Context, t *core.Title) string {
	if path := s.PinnedChildArtworkPath(ctx, t); path != "" {
		return path
	}
	return t.StillPath
}

// Apply pin-only requests without clearing the saved variants from older clients.
func (s *Service) patchArtwork(ctx context.Context, key core.RatingKey, poster, backdrop, still *string) (Artwork, error) {
	v, err := s.Artwork(ctx, key)
	if err != nil {
		return v, err
	}
	if poster != nil {
		v.PinnedPoster = *poster
	}
	if backdrop != nil {
		v.PinnedBackdrop = *backdrop
	}
	if still != nil {
		v.PinnedStill = *still
	}
	return v, s.SaveArtwork(ctx, key, v)
}

// PinnedChildArtworkPath supplies the explicitly selected metadata image for
// season and episode artwork. Owners' uploaded images still take precedence.
func (s *Service) PinnedChildArtworkPath(ctx context.Context, t *core.Title) string {
	if t == nil || t.Type != core.TypeSeason && t.Type != core.TypeEpisode {
		return ""
	}
	v, err := s.Artwork(ctx, t.Key)
	if err != nil {
		return ""
	}
	if t.Type == core.TypeEpisode {
		return v.PinnedStill
	}
	return v.PinnedPoster
}
