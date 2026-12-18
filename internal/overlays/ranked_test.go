package overlays

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/braedonsaunders/ether/internal/frontend/kit/rankedstyle"
)

func TestRankedVariantsDurableCache(t *testing.T) {
	ctx := context.Background()
	img := image.NewRGBA(image.Rect(0, 0, 64, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{220, uint8(x), uint8(y), 255})
		}
	}
	var source bytes.Buffer
	if err := png.Encode(&source, img); err != nil {
		t.Fatal(err)
	}
	opts := Options{CacheDir: t.TempDir(), MemoryCacheBytes: -1}
	s := New(nil, opts)
	seen := map[string]bool{}
	for _, wide := range []bool{false, true} {
		for _, rank := range []int{1, 7, 10} {
			data, ct, err := s.Ranked(ctx, source.Bytes(), rank, wide)
			if err != nil || ct != "image/jpeg" {
				t.Fatalf("render: %s %v", ct, err)
			}
			if seen[string(data)] {
				t.Fatal("rank/aspect cache collision")
			}
			seen[string(data)] = true
			config, _, err := image.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			w, h := 500, 750
			if wide {
				w, h = 960, 540
			}
			if config.Width != w || config.Height != h {
				t.Fatal(config)
			}
			warm, _, err := New(nil, opts).Ranked(ctx, source.Bytes(), rank, wide)
			if err != nil || !bytes.Equal(data, warm) {
				t.Fatal("durable restart differs", err)
			}
		}
	}
	large, _, err := s.Ranked(ctx, source.Bytes(), 1, false, 744)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(large))
	if err != nil || cfg.Width != 780 || cfg.Height != 1170 {
		t.Fatalf("large rank: %dx%d, %v", cfg.Width, cfg.Height, err)
	}
	sameBucket, _, err := s.Ranked(ctx, source.Bytes(), 1, false, 760)
	if err != nil || !bytes.Equal(large, sameBucket) {
		t.Fatal("nearby sizes rendered differently", err)
	}
	if _, _, err := s.Ranked(ctx, source.Bytes(), 11, false); err == nil {
		t.Fatal("accepted rank 11")
	}
}

func TestRankedBackdrop(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 90))
	for y := 0; y < 90; y++ {
		for x := 0; x < 160; x++ {
			img.SetRGBA(x, y, color.RGBA{220, 80, 40, 255})
		}
	}
	var source bytes.Buffer
	if err := png.Encode(&source, img); err != nil {
		t.Fatal(err)
	}
	s := New(nil, Options{CacheDir: t.TempDir()})
	data, _, err := s.Ranked(context.Background(), source.Bytes(), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got.Bounds() != image.Rect(0, 0, 960, 540) {
		t.Fatal(got.Bounds())
	}
	r, g, b, _ := got.At(850, 250).RGBA()
	if r < 40000 || g < 10000 || b < 5000 {
		t.Fatal("backdrop missing from wide card", r, g, b)
	}
	other, _, err := s.Ranked(context.Background(), source.Bytes(), 10, true)
	if err != nil || bytes.Equal(data, other) {
		t.Fatal("rank missing", err)
	}
}

func TestRankedLegacyInsetKeepsNumberInsidePoster(t *testing.T) {
	ctx := context.Background()
	var source bytes.Buffer
	poster := image.NewRGBA(image.Rect(0, 0, 64, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 64; x++ {
			poster.SetRGBA(x, y, color.RGBA{220, 160, 100, 255})
		}
	}
	if err := png.Encode(&source, poster); err != nil {
		t.Fatal(err)
	}
	s := New(nil, Options{CacheDir: t.TempDir()})
	for _, rank := range []int{1, 10} {
		data, _, err := s.ranked(ctx, source.Bytes(), rank, rankedstyle.Inset, 240)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if got.Bounds() != image.Rect(0, 0, 500, 750) {
			t.Fatal(got.Bounds())
		}
		// The entire top and bottom, including both left corners, stay clear.
		for _, pt := range []image.Point{{12, 12}, {250, 120}, {420, 375}, {12, 738}, {420, 650}} {
			r, g, b, _ := got.At(pt.X, pt.Y).RGBA()
			if r < 195*257 || g < 135*257 || b > 130*257 {
				t.Fatalf("rank %d altered untouched poster region at %v: rgb=(%d,%d,%d)", rank, pt, r>>8, g>>8, b>>8)
			}
		}

		// Compare full-coverage pixels before JPEG encoding. A translucent
		// white fill over this source is about (246, 231, 217), and the
		// dark stroke brings the red channel from 220 down to about 30.
		composite := rankedComposite(poster, rank, rankedstyle.Inset, 500)
		var fill, stroke image.Rectangle
		for y := 0; y < 750; y++ {
			for x := 0; x < 500; x++ {
				px := composite.RGBAAt(x, y)
				if px.R >= 244 && px.G >= 229 && px.B >= 215 && px.B <= 219 {
					fill = fill.Union(image.Rect(x, y, x+1, y+1))
				}
				if px.R < 100 {
					stroke = stroke.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		safeArea := image.Rect(28, 262, 260, 488)
		if fill.Dy() < 140 || !fill.In(safeArea) || fill.Min.Y+fill.Max.Y < 744 || fill.Min.Y+fill.Max.Y > 756 {
			t.Fatalf("rank %d translucent fill missing or not centered at the left: %v", rank, fill)
		}
		if rank == 10 && fill.Dx() < 140 {
			t.Fatalf("rank 10 is missing a digit: %v", fill)
		}
		if stroke.Empty() || !stroke.In(safeArea) || !fill.In(stroke.Inset(1)) {
			t.Fatalf("rank %d stroke %v does not surround fill %v inside safe area %v", rank, stroke, fill, safeArea)
		}
	}
}

func TestRankedPortraitMatchesRankedPoster(t *testing.T) {
	ctx := context.Background()
	var source bytes.Buffer
	poster := image.NewRGBA(image.Rect(0, 0, 100, 150))
	for y := 0; y < 150; y++ {
		for x := 0; x < 100; x++ {
			poster.SetRGBA(x, y, color.RGBA{230, 175, 110, 255})
		}
	}
	if err := png.Encode(&source, poster); err != nil {
		t.Fatal(err)
	}
	s := New(nil, Options{CacheDir: t.TempDir()})
	for _, rank := range []int{1, 10} {
		rankedBytes, ct, err := s.Ranked(ctx, source.Bytes(), rank, false, 500)
		if err != nil || ct != "image/jpeg" {
			t.Fatalf("Ranked(%d): ct=%s err=%v", rank, ct, err)
		}
		insetBytes, _, err := s.RankedPoster(ctx, source.Bytes(), rank, 500)
		if err != nil {
			t.Fatalf("RankedPoster(%d): %v", rank, err)
		}
		if !bytes.Equal(rankedBytes, insetBytes) {
			t.Fatalf("rank %d: Ranked(..., false) did not match unified RankedPoster", rank)
		}
		got, _, err := image.Decode(bytes.NewReader(rankedBytes))
		if err != nil {
			t.Fatal(err)
		}
		if got.Bounds() != image.Rect(0, 0, 500, 750) {
			t.Fatalf("rank %d bounds=%v, want 500x750", rank, got.Bounds())
		}
		// These areas are outside every rank treatment.
		for _, pt := range []image.Point{{250, 120}, {440, 200}} {
			r, g, b, _ := got.At(pt.X, pt.Y).RGBA()
			if r < 205*257 || g < 150*257 || b > 135*257 {
				t.Fatalf("rank %d altered artwork at %v: rgb=(%d,%d,%d)", rank, pt, r>>8, g>>8, b>>8)
			}
		}
	}
}
