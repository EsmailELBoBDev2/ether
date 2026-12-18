package overlays

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"slices"
	"sync"
	"testing"
	"time"

	kitimages "github.com/braedonsaunders/ether/internal/frontend/kit/images"
)

const posterBurstCount = 50

// BenchmarkPosterBurst measures the renderer and its cache without a network
// dependency. Each burst mixes distinct 1000×1500 and 2000×3000 JPEGs.
// For process peak RSS, run individual subbenchmarks in a fresh process under
// /usr/bin/time -l on macOS or /usr/bin/time -v on Linux.
func BenchmarkPosterBurst(b *testing.B) {
	var sources [posterBurstCount][]byte
	for i := range sources {
		sources[i] = burstArtwork(b, i)
	}
	age := true
	style := Settings{
		Enabled: true, Status: true, Ratings: true, Quality: true, AgeRating: &age,
		RatingLayout: RatingLayoutFrostedBar, QualityStyle: QualityStyleQualityAge,
		RibbonShape: RibbonShapeSash, RibbonFinish: RibbonFinishFrosted,
		Canvas: &CanvasDesign{Elements: []CanvasElement{
			{ID: "release-frame", Kind: "shape", Shape: "frame", Color: "#efba59", StrokeWidth: 5, Width: .96, Height: .96},
		}},
	}
	elements := PosterElements{
		StatusLabels: []string{"NEW RELEASE"}, QualityTokens: []string{"4K", "HDR", "ATMOS"},
		RatingLabels: []string{"IMDb 8.6", "RT 94%"}, NumericScore: 8.6, ContentRating: "PG-13",
	}
	// Plex fixtures request 240×360, 300×450 and 480×720. TV's larger 2×
	// rendition is also represented, using the same bucket the handler uses.
	for _, client := range []struct {
		name  string
		width int
	}{{"Web240", 240}, {"Photo300", 300}, {"Web480", 480}, {"TV780", 780}} {
		for _, kind := range []string{"Studio", "Ranked"} {
			for _, warm := range []bool{false, true} {
				state := "Cold"
				if warm {
					state = "Warm"
				}
				b.Run(client.name+"/"+kind+"/"+state, func(b *testing.B) {
					render := func(s *Service, title int) error {
						ctx := context.Background()
						if kind == "Ranked" {
							_, _, err := s.RankedPoster(ctx, sources[title], title%10+1, client.width)
							return err
						}
						_, _, err := s.compositeStudioSized(ctx, sources[title], elements, nil, nil, style, kitimages.PosterWidthBucket(client.width))
						return err
					}
					// Isolate compositor and hot-cache costs from device-specific
					// disk speed. Disk restart/pressure is a separate flow.
					s := New(nil, Options{})
					if warm {
						runPosterBurst(b, s, render)
					}
					latencies := make([]time.Duration, 0, b.N*posterBurstCount)
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						if !warm {
							b.StopTimer()
							s.ClearCache()
							b.StartTimer()
						}
						times := runPosterBurst(b, s, render)
						latencies = append(latencies, times[:]...)
					}
					b.StopTimer()
					slices.Sort(latencies)
					b.ReportMetric(float64(latencies[(len(latencies)-1)*50/100].Microseconds())/1000, "p50-ms/poster")
					b.ReportMetric(float64(latencies[(len(latencies)-1)*95/100].Microseconds())/1000, "p95-ms/poster")
					b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N)/1000, "ms/burst")
				})
			}
		}
	}
}

func runPosterBurst(b *testing.B, s *Service, render func(*Service, int) error) [posterBurstCount]time.Duration {
	b.Helper()
	var elapsed [posterBurstCount]time.Duration
	var failures [posterBurstCount]error
	var workers sync.WaitGroup
	ready := make(chan struct{})
	for i := range posterBurstCount {
		workers.Go(func() {
			<-ready
			start := time.Now()
			failures[i] = render(s, i)
			elapsed[i] = time.Since(start)
		})
	}
	close(ready)
	workers.Wait()
	for i, err := range failures {
		if err != nil {
			b.Fatalf("poster %d: %v", i, err)
		}
	}
	return elapsed
}

func burstArtwork(b *testing.B, title int) []byte {
	b.Helper()
	w, h := 1000, 1500
	if title%2 == 1 {
		w, h = 2000, 3000
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		row := img.Pix[y*img.Stride:]
		for x := range w {
			// Blend gradients, independently coloured shapes, and grain
			// so the encoders see detail across frequency bands.
			grain := ((x*371 + y*113 + title*67) ^ (x*y + title*17)) & 31
			i := x * 4
			row[i] = byte(x*161/w + y*49/h + grain + title*7)
			row[i+1] = byte((x/70+y/95+title)%4*41 + y*54/h + grain)
			row[i+2] = byte((x/121^y/91)%4*37 + x*67/w + grain + title*3)
			row[i+3] = 255
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 87}); err != nil {
		b.Fatal(fmt.Errorf("fixture %d: %w", title, err))
	}
	return out.Bytes()
}
