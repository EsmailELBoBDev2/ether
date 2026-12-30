package overlays

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"
)

// A poster that is nearly 2:3 is drawn onto exactly that shape at every size,
// with both its edges, so a 2:3 card cuts off no overlay. Another shape stays.
func TestNearlyPosterShapeIsFittedNotCut(t *testing.T) {
	s := New(nil, Options{})
	source := func(w, h int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, img.Bounds(), image.NewUniform(color.Gray{Y: 128}), image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(0, 0, w/50, h), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(w-w/50, 0, w, h), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	cfg := normalizeSettings(Settings{Details: true})
	for _, tc := range []struct{ w, h, width, wantW, wantH int }{
		{1000, 1426, 165, 165, 248}, {1000, 1426, 300, 300, 450}, {1000, 1426, 500, 500, 750}, {1000, 1426, 1000, 1000, 1500},
		{500, 706, 500, 500, 750}, {500, 780, 500, 500, 750},
		{500, 750, 500, 500, 750}, {600, 800, 600, 600, 800}, {500, 500, 500, 500, 500},
	} {
		art := source(tc.w, tc.h)
		legacy, err := s.renderPoster(t.Context(), art, []string{"4K"}, cfg, tc.width, legacyRatingMarks{})
		if err != nil {
			t.Fatal(err)
		}
		studio, err := s.renderStudioPoster(t.Context(), art, PosterElements{Year: 2025}, nil, nil, cfg, tc.width)
		if err != nil {
			t.Fatal(err)
		}
		for _, out := range [][]byte{legacy, studio} {
			img, err := jpeg.Decode(bytes.NewReader(out))
			if err != nil {
				t.Fatal(err)
			}
			b := img.Bounds()
			if b.Dx() != tc.wantW || b.Dy() != tc.wantH {
				t.Fatalf("%dx%d at %d: got %dx%d, want %dx%d", tc.w, tc.h, tc.width, b.Dx(), b.Dy(), tc.wantW, tc.wantH)
			}
			left, _, _, _ := img.At(0, b.Dy()/2).RGBA()
			_, _, right, _ := img.At(b.Dx()-1, b.Dy()/2).RGBA()
			if left>>8 < 200 || right>>8 < 200 {
				t.Fatalf("%dx%d at %d: an edge was cut", tc.w, tc.h, tc.width)
			}
		}
	}
}
