package overlays

import (
	"bytes"
	"context"
	"embed"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"

	"github.com/braedonsaunders/ether/internal/artwork"
)

// Generic quality emblems and official marks listed in THIRD_PARTY_NOTICES.md.
//
//go:embed quality_icons/*.svg quality_icons/*.png
var qualityIcons embed.FS

type qualityGlyphKey struct {
	icon   string
	height int
}

var qualityGlyphs = newPosterRasterCache[qualityGlyphKey](8<<20, func(glyph *image.Alpha) int64 {
	return int64(len(glyph.Pix))
})

func qualityIconName(tok string) string {
	switch strings.ToUpper(strings.TrimSpace(tok)) {
	case "4K", "UHD", "2160P":
		return "4k"
	case "1080P", "720P", "HD":
		return "hd"
	case "DV", "DOLBY VISION":
		return "dv"
	case "HDR", "HDR10":
		return "hdr"
	case "HDR10+":
		return "hdr10plus"
	case "ATMOS", "DOLBY ATMOS":
		return "atmos"
	case "REMUX":
		return "remux"
	default:
		return ""
	}
}

func loadQualityGlyph(ctx context.Context, tok string, height int) image.Image {
	icon := qualityIconName(tok)
	if icon == "" || height <= 0 || height > artwork.MaxRasterDimension {
		return nil
	}
	key := qualityGlyphKey{icon, height}
	qualityGlyphs.mu.Lock()
	defer qualityGlyphs.mu.Unlock()
	if glyph, ok := qualityGlyphs.items.Get(key); ok {
		return glyph
	}
	var glyph *image.Alpha
	if width := qualityBrandWidth(tok, height); width > 0 {
		src, err := readQualityMark(icon + ".png")
		if err != nil {
			return nil
		}
		h := max(1, int(math.Round(float64(width*src.Bounds().Dy())/float64(src.Bounds().Dx()))))
		glyph = image.NewAlpha(image.Rect(0, 0, width, h))
		xdraw.ApproxBiLinear.Scale(glyph, glyph.Bounds(), src, src.Bounds(), draw.Src, nil)
	} else {
		svg, err := qualityIcons.ReadFile("quality_icons/" + icon + ".svg")
		if err != nil {
			return nil
		}
		data, _, err := ratingIconRasterizer.Rasterize(ctx, "", svg, artwork.RasterOptions{Height: height, Format: "png"})
		if err != nil {
			return nil
		}
		decoded, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil
		}
		glyph = image.NewAlpha(decoded.Bounds())
		draw.Draw(glyph, glyph.Bounds(), decoded, decoded.Bounds().Min, draw.Src)
	}
	qualityGlyphs.items.Add(key, glyph)
	return glyph
}

func readQualityMark(name string) (image.Image, error) {
	file, err := qualityIcons.Open("quality_icons/" + name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return png.Decode(file)
}

// Wordmarks get a wider slot than the square generic emblems. The rasterizer
// derives the height from the original aspect ratio.
func qualityBrandWidth(token string, height int) int {
	switch qualityIconName(token) {
	case "dv", "atmos", "hdr10plus":
		return 4 * height
	default:
		return 0
	}
}

func qualityInlineWidth(face font.Face, token string, iconH, iconGap int) int {
	width := font.MeasureString(face, token).Ceil()
	if brandWidth := qualityBrandWidth(token, iconH); brandWidth != 0 {
		return max(brandWidth, width)
	}
	if qualityIconName(token) != "" {
		width += iconH + iconGap
	}
	return width
}

func paintQualityGlyph(dst *image.RGBA, rect image.Rectangle, glyph image.Image, ink color.NRGBA) {
	b := glyph.Bounds()
	pos := image.Pt(rect.Min.X+(rect.Dx()-b.Dx())/2, rect.Min.Y+(rect.Dy()-b.Dy())/2)
	draw.DrawMask(dst, image.Rectangle{Min: pos, Max: pos.Add(b.Size())}, image.NewUniform(ink), image.Point{}, glyph, b.Min, draw.Over)
}

func paintQualityInline(ctx context.Context, dst *image.RGBA, rect image.Rectangle, face font.Face, token string, iconH, iconGap int, accent, ink color.NRGBA) {
	if glyph := loadQualityGlyph(ctx, token, iconH); glyph != nil {
		if qualityBrandWidth(token, iconH) > 0 {
			paintQualityGlyph(dst, rect, glyph, ink)
			return
		}
		iconRect := image.Rect(rect.Min.X, rect.Min.Y, rect.Min.X+iconH, rect.Max.Y)
		paintQualityGlyph(dst, iconRect, glyph, accent)
		rect.Min.X += iconH + iconGap
	}
	drawCenteredText(dst, face, token, rect, ink)
}

func qualityAccentColor(tok string) color.NRGBA {
	switch strings.ToUpper(strings.TrimSpace(tok)) {
	case "4K", "UHD", "2160P":
		return color.NRGBA{R: 239, G: 199, B: 108, A: 255}
	case "DV", "DOLBY VISION":
		return color.NRGBA{R: 184, G: 152, B: 255, A: 255}
	case "HDR", "HDR10", "HDR10+":
		return color.NRGBA{R: 248, G: 182, B: 70, A: 255}
	case "ATMOS":
		return color.NRGBA{R: 86, G: 194, B: 255, A: 255}
	case "DTS:X", "DTS":
		return color.NRGBA{R: 72, G: 212, B: 224, A: 255}
	case "REMUX":
		return color.NRGBA{R: 88, G: 218, B: 162, A: 255}
	case "IMAX":
		return color.NRGBA{R: 120, G: 175, B: 255, A: 255}
	case "1080P", "720P", "HD":
		return color.NRGBA{R: 206, G: 216, B: 230, A: 255}
	default:
		return color.NRGBA{R: 226, G: 232, B: 240, A: 255}
	}
}

func qualityEmblemParts(tok string) (primary, secondary string) {
	u := strings.ToUpper(strings.TrimSpace(tok))
	switch u {
	case "4K", "UHD", "2160P":
		return "4K", "UHD"
	case "1080P":
		return "1080p", "HD"
	case "720P":
		return "720p", "HD"
	case "DV", "DOLBY VISION":
		return "Dolby Vision", ""
	case "HDR10+":
		return "HDR10+", ""
	case "HDR10":
		return "HDR", "10"
	case "HDR":
		return "HDR", "PQ"
	case "ATMOS":
		return "Dolby Atmos", ""
	case "DTS:X":
		return "DTS:X", ""
	case "REMUX":
		return "REMUX", "LOSSLESS"
	case "IMAX":
		return "IMAX", ""
	default:
		return u, ""
	}
}
