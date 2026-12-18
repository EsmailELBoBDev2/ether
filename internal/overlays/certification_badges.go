package overlays

import (
	"bytes"
	"context"
	"embed"
	"image"
	"image/draw"
	"image/png"
	"strings"
	"sync"

	"github.com/braedonsaunders/ether/internal/artwork"
	"github.com/braedonsaunders/ether/internal/contentrating"
	xdraw "golang.org/x/image/draw"
)

//go:embed certification_badges/*.svg
var certificationAssets embed.FS

var certificationRasterizer = artwork.NewSVGRasterizer()

// Only embedded artwork can enter this process-wide cache.
var certifications = func() map[string]*certificationAsset {
	entries, _ := certificationAssets.ReadDir("certification_badges")
	assets := make(map[string]*certificationAsset, len(entries))
	for _, entry := range entries {
		key := strings.TrimSuffix(entry.Name(), ".svg")
		assets[key] = &certificationAsset{file: "certification_badges/" + entry.Name()}
	}
	return assets
}()

type certificationAsset struct {
	file string
	mu   sync.Mutex
	img  image.Image
}

var certificationLabelDashes = strings.NewReplacer("‐", "-", "‑", "-", "–", "-", "_", "-")

func certificationBadgeKey(country, label string) string {
	label = strings.ToLower(strings.Join(strings.Fields(label), ""))
	label = certificationLabelDashes.Replace(label)
	switch country {
	case "US", "PR", "VI":
		country = "US"
		if contentrating.IsNotRated(label) {
			label = "nr"
		}
	case "DE":
		label = strings.TrimPrefix(label, "fsk")
	case "AU":
		if label == "ma" || label == "ma15" {
			label = "ma15+"
		} else if label == "r18" {
			label = "r18+"
		}
	case "BR":
		if label == "livre" || label == "al" {
			label = "l"
		}
	case "NZ":
		if label == "16" || label == "18" {
			label = "r" + label
		}
	}
	key := strings.ToLower(country) + "-" + label
	if certifications[key] == nil {
		return ""
	}
	return key
}

func loadCertificationBadge(ctx context.Context, key string) image.Image {
	asset := certifications[key]
	if asset == nil {
		return nil
	}
	asset.mu.Lock()
	defer asset.mu.Unlock()
	if asset.img == nil {
		svg, err := certificationAssets.ReadFile(asset.file)
		if err != nil {
			return nil
		}
		data, _, err := certificationRasterizer.Rasterize(ctx, "", svg, artwork.RasterOptions{Height: 128, Format: "png"})
		if err != nil {
			return nil
		}
		asset.img, _ = png.Decode(bytes.NewReader(data))
	}
	return asset.img
}

func certificationWidth(img image.Image, height int) int {
	bounds := img.Bounds()
	return max(1, (height*bounds.Dx()+bounds.Dy()-1)/bounds.Dy())
}

func paintCertification(dst *image.RGBA, badge image.Image, rect image.Rectangle) {
	height := min(rect.Dy(), rect.Dx()*badge.Bounds().Dy()/badge.Bounds().Dx())
	width := certificationWidth(badge, height)
	x, y := rect.Min.X+(rect.Dx()-width)/2, rect.Min.Y+(rect.Dy()-height)/2
	xdraw.CatmullRom.Scale(dst, image.Rect(x, y, x+width, y+height), badge, badge.Bounds(), draw.Over, nil)
}
