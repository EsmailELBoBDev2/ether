package overlays

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"testing"
)

func TestBackdropLogoAboveWrappedRatings(t *testing.T) {
	s := New(nil, Options{})
	art := makeTestPosterJPEG(t, 1920, 1080, color.RGBA{8, 18, 31, 255})
	logo := makeTestLogoPNG(t, 360, 320)
	cfg := normalizeSettings(Settings{Ratings: true, Details: true, RatingLayout: RatingLayoutMinimalist, ArtworkMode: ArtworkModeTextless, Canvas: &CanvasDesign{}}).forLandscape()
	cfg.RatingSources = []string{"imdb", "tmdb"}
	e := PosterElements{Year: 2025}
	for range 32 {
		e.RatingLabels = append(e.RatingLabels, "Critics 86/100")
	}
	cp := &canvasPreview{landscape: true}
	if _, err := s.renderStudioPoster(context.WithValue(t.Context(), canvasPreviewKey{}, cp), art, e, nil, logo, cfg, 1920); err != nil {
		t.Fatal(err)
	}
	var bottom, top float64
	for _, l := range cp.Layers {
		switch l.ID {
		case "logo":
			bottom = l.Y + l.Height
		case "ratings":
			top = l.Y
		}
	}
	if bottom == 0 || bottom >= top {
		t.Errorf("preview logo ends at %f, ratings start at %f", bottom, top)
	}

	// Measure the gap between the white logo and the first white row on the JPEG.
	data, err := s.renderStudioPoster(t.Context(), art, e, nil, logo, cfg, 1920)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	logoEnd, rowStart := -1, 1080
	for y := range 1080 {
		_, _, b, _ := img.At(960, y).RGBA()
		if y < int(top*1080) && b > 180*257 {
			logoEnd = y
		}
		for x := 60; x < 350; x++ {
			_, _, b, _ = img.At(x, y).RGBA()
			if b > 180*257 {
				rowStart = min(rowStart, y)
				break
			}
		}
	}
	if logoEnd < 0 || rowStart == 1080 || rowStart-logoEnd < 24 {
		t.Errorf("logo ends at %d, first row starts at %d", logoEnd, rowStart)
	}
}
