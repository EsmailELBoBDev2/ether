package overlays

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

// PosterElements carries structured, truthful facts for studio layout placement
// without requiring fragile string parsing of flattened labels.
type PosterElements struct {
	StatusLabels  []string `json:"statusLabels,omitempty"`
	QualityTokens []string `json:"qualityTokens,omitempty"`
	RatingLabels  []string `json:"ratingLabels,omitempty"`
	DetailParts   []string `json:"detailParts,omitempty"`
	PluginLabels  []string `json:"pluginLabels,omitempty"`
	NumericScore  float64  `json:"numericScore,omitempty"`
	ContentRating string   `json:"contentRating,omitempty"`
	Year          int      `json:"year,omitempty"`
}

func (e PosterElements) hasVisualContent(cfg Settings, hasLogo bool) bool {
	if hasLogo && cfg.ArtworkMode == ArtworkModeTextless {
		return true
	}
	if cfg.Vignette == VignetteDark || cfg.Vignette == VignetteTinted {
		return true
	}
	if cfg.Status && cfg.RibbonShape != RibbonShapeOff && (len(e.StatusLabels) > 0 || len(e.PluginLabels) > 0) {
		return true
	}
	if cfg.Quality && cfg.QualityStyle != QualityStyleOff {
		if len(e.QualityTokens) > 0 || (cfg.ShowAgeRating() && e.ContentRating != "") {
			return true
		}
	}
	if cfg.Ratings && cfg.RatingLayout != RatingLayoutOff && (len(e.RatingLabels) > 0 || e.NumericScore > 0) {
		return true
	}
	if cfg.Details && cfg.RatingLayout != RatingLayoutOff && len(e.DetailParts) > 0 {
		return true
	}
	return false
}

// samplePosterColor inspects a bounded 16x24 grid across the poster to derive a
// deep artwork-tinted base color and a legible highlight accent in under 0.2ms.
func samplePosterColor(img image.Image) (tint color.NRGBA, accent color.NRGBA) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return color.NRGBA{R: 12, G: 18, B: 28, A: 255}, color.NRGBA{R: 212, G: 165, B: 116, A: 255}
	}
	const cols, rows = 16, 24
	var sumR, sumG, sumB float64
	var bestSat float64 = -1
	bestR, bestG, bestB := uint8(212), uint8(165), uint8(116)
	count := 0
	for ry := 0; ry < rows; ry++ {
		y := b.Min.Y + (ry*h)/rows
		for rx := 0; rx < cols; rx++ {
			x := b.Min.X + (rx*w)/cols
			r16, g16, b16, _ := img.At(x, y).RGBA()
			r, g, bl := float64(r16>>8), float64(g16>>8), float64(b16>>8)
			sumR += r
			sumG += g
			sumB += bl
			count++

			maxC := math.Max(r, math.Max(g, bl))
			minC := math.Min(r, math.Min(g, bl))
			lum := (maxC + minC) / 510.0
			sat := 0.0
			if maxC > 0 {
				sat = (maxC - minC) / maxC
			}
			// Prefer moderately bright, saturated tones for artwork-matched accents.
			score := sat * (1.0 - math.Abs(lum-0.55))
			if score > bestSat && maxC > 70 {
				bestSat = score
				bestR, bestG, bestB = uint8(r), uint8(g), uint8(bl)
			}
		}
	}
	if count == 0 {
		return color.NRGBA{R: 12, G: 18, B: 28, A: 255}, color.NRGBA{R: 212, G: 165, B: 116, A: 255}
	}
	// Deepen the average hue so frosted surfaces and vignettes stay readable.
	avgR := uint8(math.Min(48, (sumR/float64(count))*0.26))
	avgG := uint8(math.Min(48, (sumG/float64(count))*0.26))
	avgB := uint8(math.Min(56, (sumB/float64(count))*0.28))
	return color.NRGBA{R: avgR, G: avgG, B: avgB, A: 255}, color.NRGBA{R: bestR, G: bestG, B: bestB, A: 255}
}

func parseHexAccent(hexStr string) color.NRGBA {
	if len(hexStr) == 7 && hexStr[0] == '#' {
		if raw, err := hex.DecodeString(hexStr[1:]); err == nil && len(raw) == 3 {
			return color.NRGBA{R: raw[0], G: raw[1], B: raw[2], A: 255}
		}
	}
	return color.NRGBA{R: 212, G: 165, B: 116, A: 255}
}

func scoreTierColor(score float64, palette string, sampledAccent, customAccent color.NRGBA) color.NRGBA {
	switch palette {
	case RatingPalettePoster:
		return sampledAccent
	case RatingPaletteAccent:
		return customAccent
	default:
		switch {
		case score >= 8.0:
			return color.NRGBA{R: 234, G: 179, B: 8, A: 255} // Gold
		case score >= 6.5:
			return color.NRGBA{R: 203, G: 213, B: 225, A: 255} // Silver
		default:
			return color.NRGBA{R: 217, G: 119, B: 6, A: 255} // Bronze
		}
	}
}

func (s *Service) paintStudio(ctx context.Context, dst *image.RGBA, elements PosterElements, labels []string, logoBytes []byte, cfg Settings) error {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	scale := float64(w) / 500.0
	if w > h {
		// Landscape 16:9 card scales relative to height so overlays match portrait density.
		scale = float64(h) / 540.0
	}
	sc := func(v float64) int { return max(1, int(math.Round(v*scale))) }

	tint, posterAccent := samplePosterColor(dst)
	customAccent := parseHexAccent(cfg.Accent)
	scoreColor := scoreTierColor(elements.NumericScore, cfg.RatingPalette, posterAccent, customAccent)

	// 1. Vignette scrim (artwork-tinted or dark cinema scrim)
	if cfg.Vignette == VignetteTinted || cfg.Vignette == VignetteDark {
		base := color.NRGBA{R: 9, G: 13, B: 20, A: 255}
		if cfg.Vignette == VignetteTinted {
			base = tint
		}
		paintStudioVignette(dst, base)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 2. Clearlogo overlay (when textless mode is enabled and logo bytes exist)
	bottomReserve := sc(28)
	if cfg.Ratings && cfg.RatingLayout != RatingLayoutOff && (len(elements.RatingLabels) > 0 || elements.NumericScore > 0 || len(elements.DetailParts) > 0) {
		switch cfg.RatingLayout {
		case RatingLayoutFrostedBar, RatingLayoutScoreBar:
			bottomReserve = sc(86)
		case RatingLayoutMinimalist, RatingLayoutClean:
			bottomReserve = sc(62)
		default:
			bottomReserve = sc(78)
		}
	}
	if cfg.ArtworkMode == ArtworkModeTextless && len(logoBytes) > 0 {
		paintClearlogo(dst, logoBytes, cfg.LogoSize, bottomReserve, scale)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 3. Status ribbon / notch / sash (top zone)
	if cfg.Status && cfg.RibbonShape != RibbonShapeOff {
		ribbonText := ""
		if len(elements.StatusLabels) > 0 {
			ribbonText = elements.StatusLabels[0]
		} else if len(elements.PluginLabels) > 0 {
			ribbonText = elements.PluginLabels[0]
		}
		if ribbonText != "" {
			if err := s.paintStudioRibbon(dst, ribbonText, cfg, tint, posterAccent, customAccent, scale); err != nil {
				return err
			}
		}
	}

	// 4. Quality & age rating marks (top-right zone, strictly truthful)
	if cfg.Quality && cfg.QualityStyle != QualityStyleOff && cfg.QualityStyle != QualityStylePills {
		if err := s.paintStudioQuality(dst, elements, cfg, tint, scoreColor, posterAccent, scale); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 5. Bottom ratings & details zone
	if cfg.Ratings || cfg.Details {
		switch cfg.RatingLayout {
		case RatingLayoutFrostedBar:
			return s.paintFrostedBar(dst, elements, cfg, tint, scoreColor, scale)
		case RatingLayoutScoreBar:
			return s.paintScoreBar(dst, elements, cfg, tint, scoreColor, scale)
		case RatingLayoutMinimalist:
			return s.paintMinimalistRating(dst, elements, cfg, scoreColor, scale)
		case RatingLayoutClean:
			return s.paintCleanRating(dst, elements, cfg, scoreColor, scale)
		case RatingLayoutOff:
			return nil
		default:
			// Preserve pill renderer when RatingLayout is pills or empty alongside other studio features.
			if len(labels) > 0 {
				return s.paintBadges(dst, labels, cfg)
			}
		}
	}
	return nil
}

func paintStudioVignette(dst *image.RGBA, base color.NRGBA) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	bottomH := int(float64(h) * 0.46)
	for offset := 0; offset < bottomH; offset++ {
		y := h - 1 - offset
		t := 1.0 - float64(offset)/float64(bottomH)
		// Smooth quadratic ease so the gradient never forms a hard shelf line.
		alpha := uint8(math.Round(228 * t * t))
		c := color.NRGBA{R: base.R, G: base.G, B: base.B, A: alpha}
		draw.Draw(dst, image.Rect(0, y, w, y+1), image.NewUniform(c), image.Point{}, draw.Over)
	}
	topH := int(float64(h) * 0.20)
	for offset := 0; offset < topH; offset++ {
		t := 1.0 - float64(offset)/float64(topH)
		alpha := uint8(math.Round(135 * t * t))
		c := color.NRGBA{R: base.R, G: base.G, B: base.B, A: alpha}
		draw.Draw(dst, image.Rect(0, offset, w, offset+1), image.NewUniform(c), image.Point{}, draw.Over)
	}
}

func paintClearlogo(dst *image.RGBA, logoBytes []byte, sizeMode string, bottomReserve int, scale float64) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(logoBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 20_000_000 {
		return
	}
	logoImg, _, err := image.Decode(bytes.NewReader(logoBytes))
	if err != nil {
		return
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	maxWFrac, maxHFrac := 0.72, 0.20
	switch sizeMode {
	case "small":
		maxWFrac, maxHFrac = 0.56, 0.15
	case "large":
		maxWFrac, maxHFrac = 0.84, 0.25
	}
	maxW := int(float64(w) * maxWFrac)
	maxH := int(float64(h) * maxHFrac)
	if maxW <= 0 || maxH <= 0 {
		return
	}
	ratio := math.Min(float64(maxW)/float64(cfg.Width), float64(maxH)/float64(cfg.Height))
	tw := max(1, int(math.Round(float64(cfg.Width)*ratio)))
	th := max(1, int(math.Round(float64(cfg.Height)*ratio)))

	scaled := image.NewRGBA(image.Rect(0, 0, tw, th))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), logoImg, logoImg.Bounds(), draw.Src, nil)

	x := (w - tw) / 2
	y := h - bottomReserve - th - max(8, int(math.Round(12*scale)))
	if y < int(float64(h)*0.42) {
		y = int(float64(h) * 0.42)
	}

	// Soft drop shadow from logo alpha channel so white logos read on bright frames.
	shadowOffset := max(2, int(math.Round(3*scale)))
	shadowMask := image.NewAlpha(image.Rect(0, 0, tw, th))
	for sy := 0; sy < th; sy++ {
		for sx := 0; sx < tw; sx++ {
			a := scaled.RGBAAt(sx, sy).A
			if a > 0 {
				shadowMask.SetAlpha(sx, sy, color.Alpha{A: uint8(uint16(a) * 165 / 255)})
			}
		}
	}
	shadowRect := image.Rect(x, y+shadowOffset, x+tw, y+shadowOffset+th)
	draw.DrawMask(dst, shadowRect, image.NewUniform(color.NRGBA{R: 0, G: 0, B: 0, A: 255}), image.Point{}, shadowMask, image.Point{}, draw.Over)
	draw.Draw(dst, image.Rect(x, y, x+tw, y+th), scaled, image.Point{}, draw.Over)
}

func (s *Service) paintStudioRibbon(dst *image.RGBA, label string, cfg Settings, tint, posterAccent, customAccent color.NRGBA, scale float64) error {
	label = sanitizeLabel(label)
	if label == "" {
		return nil
	}
	w := dst.Bounds().Dx()
	fill := color.NRGBA{R: tint.R, G: tint.G, B: tint.B, A: 205}
	ink := color.NRGBA{R: 248, G: 249, B: 251, A: 255}
	if cfg.RibbonFinish == RibbonFinishFilled {
		fill = posterAccent
		if cfg.RatingPalette == RatingPaletteAccent {
			fill = customAccent
		}
		fill.A = 242
		ink = readableInk(fill)
	}

	switch cfg.RibbonShape {
	case RibbonShapeNotch:
		fontSize := math.Max(11, 13.5*scale)
		face, err := s.renderFace(fontSize)
		if err != nil {
			return err
		}
		defer face.Close()
		textW := font.MeasureString(face, label).Ceil()
		padX := max(14, int(math.Round(22*scale)))
		nh := max(24, int(math.Round(34*scale)))
		nw := min(w-max(24, int(math.Round(40*scale))), textW+2*padX)
		x0 := (w - nw) / 2
		notchRect := image.Rect(x0, 0, x0+nw, nh)
		drawTopNotch(dst, notchRect, max(8, int(math.Round(10*scale))), fill, color.NRGBA{R: 255, G: 255, B: 255, A: 65})
		drawCenteredText(dst, face, label, notchRect, ink)
	case RibbonShapeSash:
		fontSize := math.Max(10, 12.5*scale)
		face, err := s.renderFace(fontSize)
		if err != nil {
			return err
		}
		defer face.Close()
		paintDiagonalSash(dst, face, label, fill, ink, scale)
	default:
		fontSize := math.Max(11, 13*scale)
		face, err := s.renderFace(fontSize)
		if err != nil {
			return err
		}
		defer face.Close()
		margin := max(12, int(math.Round(18*scale)))
		padX := max(10, int(math.Round(14*scale)))
		ph := max(24, int(math.Round(32*scale)))
		pw := min(w-2*margin, font.MeasureString(face, label).Ceil()+2*padX)
		rect := image.Rect(margin, margin, margin+pw, margin+ph)
		rounded(dst, rect, max(7, int(math.Round(9*scale))), color.NRGBA{R: 255, G: 255, B: 255, A: 68})
		rounded(dst, rect.Inset(1), max(6, int(math.Round(8*scale))), fill)
		drawCenteredText(dst, face, label, rect, ink)
	}
	return nil
}

func drawTopNotch(dst *image.RGBA, rect image.Rectangle, radius int, fill, border color.NRGBA) {
	mask := image.NewAlpha(rect)
	taper := max(4, radius/2)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		frac := float64(y-rect.Min.Y) / math.Max(1, float64(rect.Dy()))
		inset := int(math.Round(frac * float64(taper)))
		left := rect.Min.X + inset
		right := rect.Max.X - inset
		for x := rect.Min.X; x < rect.Max.X; x++ {
			if x < left || x >= right {
				continue
			}
			cov := 1.0
			if y >= rect.Max.Y-radius {
				cx := max(left+radius, min(x, right-radius-1))
				cy := rect.Max.Y - radius - 1
				dist := math.Hypot(float64(x-cx), float64(y-cy))
				cov = math.Max(0, math.Min(1, float64(radius)+0.5-dist))
			}
			mask.SetAlpha(x, y, color.Alpha{A: uint8(255 * cov)})
		}
	}
	draw.DrawMask(dst, rect, image.NewUniform(border), image.Point{}, mask, rect.Min, draw.Over)
	inner := image.Rect(rect.Min.X+1, rect.Min.Y, rect.Max.X-1, rect.Max.Y-1)
	if inner.Dx() > 2 && inner.Dy() > 2 {
		innerMask := image.NewAlpha(inner)
		for y := inner.Min.Y; y < inner.Max.Y; y++ {
			frac := float64(y-inner.Min.Y) / math.Max(1, float64(inner.Dy()))
			inset := int(math.Round(frac * float64(taper)))
			left := inner.Min.X + inset
			right := inner.Max.X - inset
			for x := inner.Min.X; x < inner.Max.X; x++ {
				if x < left || x >= right {
					continue
				}
				cov := 1.0
				if y >= inner.Max.Y-max(1, radius-1) {
					r := max(1, radius-1)
					cx := max(left+r, min(x, right-r-1))
					cy := inner.Max.Y - r - 1
					dist := math.Hypot(float64(x-cx), float64(y-cy))
					cov = math.Max(0, math.Min(1, float64(r)+0.5-dist))
				}
				innerMask.SetAlpha(x, y, color.Alpha{A: uint8(255 * cov)})
			}
		}
		draw.DrawMask(dst, inner, image.NewUniform(fill), image.Point{}, innerMask, inner.Min, draw.Over)
	}
}

// paintDiagonalSash renders a crisp 45-degree corner ribbon in pure Go by
// drawing the horizontal strip first and bilinear-rotating onto top-left dst.
func paintDiagonalSash(dst *image.RGBA, face font.Face, label string, fill, ink color.NRGBA, scale float64) {
	stripW := max(150, int(math.Round(240*scale)))
	stripH := max(24, int(math.Round(34*scale)))
	strip := image.NewRGBA(image.Rect(0, 0, stripW, stripH))
	draw.Draw(strip, strip.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	// Subtle top/bottom hairline borders on the sash.
	border := color.NRGBA{R: 255, G: 255, B: 255, A: 72}
	draw.Draw(strip, image.Rect(0, 0, stripW, 1), image.NewUniform(border), image.Point{}, draw.Over)
	draw.Draw(strip, image.Rect(0, stripH-1, stripW, stripH), image.NewUniform(border), image.Point{}, draw.Over)
	drawCenteredText(strip, face, label, strip.Bounds(), ink)

	// Center of the rotated sash sits along the top-left diagonal.
	cx := float64(max(44, int(math.Round(62*scale))))
	cy := cx
	const invSqrt2 = 0.7071067811865476
	halfW := float64(stripW) / 2.0
	halfH := float64(stripH) / 2.0
	limit := min(dst.Bounds().Dx(), min(dst.Bounds().Dy(), max(120, int(math.Round(200*scale)))))

	for dy := 0; dy < limit; dy++ {
		for dx := 0; dx < limit; dx++ {
			rx := float64(dx) - cx
			ry := float64(dy) - cy
			// Inverse rotation by +45 deg maps destination to horizontal strip coords.
			sx := (rx-ry)*invSqrt2 + halfW
			sy := (rx+ry)*invSqrt2 + halfH
			if sx < 0 || sx >= float64(stripW-1) || sy < 0 || sy >= float64(stripH-1) {
				continue
			}
			srcColor := sampleBilinear(strip, sx, sy)
			if srcColor.A == 0 {
				continue
			}
			blendOver(dst, dx, dy, srcColor)
		}
	}
}

func sampleBilinear(src *image.RGBA, x, y float64) color.NRGBA {
	x0, y0 := int(x), int(y)
	fx, fy := x-float64(x0), y-float64(y0)
	c00 := src.RGBAAt(x0, y0)
	c10 := src.RGBAAt(x0+1, y0)
	c01 := src.RGBAAt(x0, y0+1)
	c11 := src.RGBAAt(x0+1, y0+1)
	lerp := func(a, b, c, d uint8) uint8 {
		top := float64(a)*(1-fx) + float64(b)*fx
		bot := float64(c)*(1-fx) + float64(d)*fx
		return uint8(math.Round(top*(1-fy) + bot*fy))
	}
	a := lerp(c00.A, c10.A, c01.A, c11.A)
	if a == 0 {
		return color.NRGBA{}
	}
	pr := lerp(c00.R, c10.R, c01.R, c11.R)
	pg := lerp(c00.G, c10.G, c01.G, c11.G)
	pb := lerp(c00.B, c10.B, c01.B, c11.B)
	return color.NRGBA{
		R: uint8(min(255, int(pr)*255/int(a))),
		G: uint8(min(255, int(pg)*255/int(a))),
		B: uint8(min(255, int(pb)*255/int(a))),
		A: a,
	}
}

func blendOver(dst *image.RGBA, x, y int, src color.NRGBA) {
	if src.A == 0 {
		return
	}
	if src.A == 255 {
		dst.SetRGBA(x, y, color.RGBA{R: src.R, G: src.G, B: src.B, A: 255})
		return
	}
	bg := dst.RGBAAt(x, y)
	sa := float64(src.A) / 255.0
	inv := 1.0 - sa
	dst.SetRGBA(x, y, color.RGBA{
		R: uint8(math.Round(float64(src.R)*sa + float64(bg.R)*inv)),
		G: uint8(math.Round(float64(src.G)*sa + float64(bg.G)*inv)),
		B: uint8(math.Round(float64(src.B)*sa + float64(bg.B)*inv)),
		A: 255,
	})
}

func (s *Service) paintStudioQuality(dst *image.RGBA, elements PosterElements, cfg Settings, tint, scoreColor, posterAccent color.NRGBA, scale float64) error {
	w := dst.Bounds().Dx()
	tokens := elements.QualityTokens
	age := ""
	if cfg.ShowAgeRating() {
		age = strings.TrimSpace(elements.ContentRating)
	}
	if len(tokens) == 0 && age == "" {
		return nil
	}
	bg := color.NRGBA{R: tint.R, G: tint.G, B: tint.B, A: 215}
	border := color.NRGBA{R: 255, G: 255, B: 255, A: 68}
	ink := color.NRGBA{R: 248, G: 249, B: 251, A: 255}
	margin := max(12, int(math.Round(18*scale)))

	switch cfg.QualityStyle {
	case QualityStyleBookmark:
		if len(tokens) == 0 && age == "" {
			return nil
		}
		line1 := age
		line2 := ""
		if len(tokens) > 0 {
			line1 = tokens[0]
			if len(tokens) > 1 {
				line2 = tokens[1]
			} else if age != "" {
				line2 = age
			}
		}
		bw := max(44, int(math.Round(66*scale)))
		bh := max(46, int(math.Round(66*scale)))
		notchDepth := max(8, int(math.Round(13*scale)))
		x0 := w - margin - bw
		rect := image.Rect(x0, 0, x0+bw, bh)
		drawBookmark(dst, rect, notchDepth, bg, border)
		f1, err := s.renderFace(math.Max(10, 14*scale))
		if err != nil {
			return err
		}
		defer f1.Close()
		drawCenteredText(dst, f1, line1, image.Rect(x0, max(4, int(math.Round(8*scale))), x0+bw, bh/2), ink)
		if line2 != "" {
			f2, err := s.renderFace(math.Max(9, 11.5*scale))
			if err != nil {
				return err
			}
			defer f2.Close()
			drawCenteredText(dst, f2, line2, image.Rect(x0, bh/2-2, x0+bw, bh-notchDepth), scoreColor)
		}
	case QualityStyleEdgePill:
		if len(tokens) == 0 {
			return nil
		}
		return s.drawTopRightPill(dst, tokens[0], margin, bg, border, ink, scale)
	case QualityStyleAgeOnly:
		if age == "" {
			return nil
		}
		return s.drawTopRightPill(dst, age, margin, bg, border, ink, scale)
	case QualityStyleQualityAge:
		parts := append([]string{}, tokens...)
		if age != "" {
			parts = append(parts, age)
		}
		if len(parts) == 0 {
			return nil
		}
		accentBorder := posterAccent
		accentBorder.A = 200
		return s.drawTopRightPill(dst, strings.Join(parts, " · "), margin, bg, accentBorder, ink, scale)
	case QualityStyleIconRow:
		if len(tokens) == 0 {
			return nil
		}
		face, err := s.renderFace(math.Max(10, 12*scale))
		if err != nil {
			return err
		}
		defer face.Close()
		gap := max(4, int(math.Round(6*scale)))
		padX := max(8, int(math.Round(10*scale)))
		ph := max(22, int(math.Round(28*scale)))
		rightX := w - margin
		for i := len(tokens) - 1; i >= 0; i-- {
			tok := tokens[i]
			pw := font.MeasureString(face, tok).Ceil() + 2*padX
			if rightX-pw < margin {
				break
			}
			rect := image.Rect(rightX-pw, margin, rightX, margin+ph)
			rounded(dst, rect, max(5, int(math.Round(7*scale))), border)
			rounded(dst, rect.Inset(1), max(4, int(math.Round(6*scale))), bg)
			drawCenteredText(dst, face, tok, rect, ink)
			rightX -= pw + gap
		}
	}
	return nil
}

func (s *Service) drawTopRightPill(dst *image.RGBA, text string, margin int, bg, border, ink color.NRGBA, scale float64) error {
	face, err := s.renderFace(math.Max(10, 12.5*scale))
	if err != nil {
		return err
	}
	defer face.Close()
	w := dst.Bounds().Dx()
	padX := max(10, int(math.Round(13*scale)))
	ph := max(24, int(math.Round(30*scale)))
	pw := min(w-2*margin, font.MeasureString(face, text).Ceil()+2*padX)
	rect := image.Rect(w-margin-pw, margin, w-margin, margin+ph)
	rounded(dst, rect, max(6, int(math.Round(8*scale))), border)
	rounded(dst, rect.Inset(1), max(5, int(math.Round(7*scale))), bg)
	drawCenteredText(dst, face, text, rect, ink)
	return nil
}

func drawBookmark(dst *image.RGBA, rect image.Rectangle, notchDepth int, fill, border color.NRGBA) {
	midX := (rect.Min.X + rect.Max.X) / 2
	halfW := math.Max(1, float64(rect.Dx())/2.0)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			distFromCenter := math.Abs(float64(x - midX))
			cutoffY := float64(rect.Max.Y-notchDepth) + float64(notchDepth)*(distFromCenter/halfW)
			if float64(y) > cutoffY {
				continue
			}
			isBorder := x == rect.Min.X || x == rect.Max.X-1 || math.Abs(float64(y)-cutoffY) < 1.2
			if isBorder {
				blendOver(dst, x, y, border)
			} else {
				blendOver(dst, x, y, fill)
			}
		}
	}
}

func (s *Service) paintFrostedBar(dst *image.RGBA, elements PosterElements, cfg Settings, tint, scoreColor color.NRGBA, scale float64) error {
	leftText := primaryRatingText(elements, cfg)
	rightText := strings.Join(elements.DetailParts, " · ")
	if leftText == "" && rightText == "" {
		return nil
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	margin := max(12, int(math.Round(20*scale)))
	barH := max(36, int(math.Round(50*scale)))
	rect := image.Rect(margin, h-margin-barH, w-margin, h-margin)

	rounded(dst, rect, max(9, int(math.Round(12*scale))), color.NRGBA{R: 255, G: 255, B: 255, A: 68})
	rounded(dst, rect.Inset(1), max(8, int(math.Round(11*scale))), color.NRGBA{R: tint.R, G: tint.G, B: tint.B, A: 205})

	padX := max(12, int(math.Round(18*scale)))
	ink := color.NRGBA{R: 248, G: 249, B: 251, A: 255}
	muted := color.NRGBA{R: 224, G: 230, B: 238, A: 225}

	if leftText != "" {
		fScore, err := s.renderFace(math.Max(13, 19*scale))
		if err != nil {
			return err
		}
		defer fScore.Close()
		dotR := max(4, int(math.Round(5.5*scale)))
		cy := rect.Min.Y + barH/2
		cx := rect.Min.X + padX + dotR
		if !cfg.HideDot {
			rounded(dst, image.Rect(cx-dotR, cy-dotR, cx+dotR, cy+dotR), dotR, scoreColor)
		}
		textX := rect.Min.X + padX
		if !cfg.HideDot {
			textX = cx + dotR + max(7, int(math.Round(10*scale)))
		}
		drawLeftText(dst, fScore, leftText, textX, rect, ink)
	}
	if rightText != "" {
		fMeta, err := s.renderFace(math.Max(11, 14.5*scale))
		if err != nil {
			return err
		}
		defer fMeta.Close()
		drawRightText(dst, fMeta, rightText, rect.Max.X-padX, rect, muted)
	}
	return nil
}

func (s *Service) paintScoreBar(dst *image.RGBA, elements PosterElements, cfg Settings, tint, scoreColor color.NRGBA, scale float64) error {
	leftText := primaryRatingText(elements, cfg)
	rightText := strings.Join(elements.DetailParts, " · ")
	if leftText == "" && rightText == "" {
		return nil
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	stripH := max(44, int(math.Round(62*scale)))
	stripRect := image.Rect(0, h-stripH, w, h)
	draw.Draw(dst, stripRect, image.NewUniform(color.NRGBA{R: tint.R, G: tint.G, B: tint.B, A: 215}), image.Point{}, draw.Over)

	margin := max(14, int(math.Round(24*scale)))
	textBand := image.Rect(margin, h-stripH+max(4, int(math.Round(6*scale))), w-margin, h-max(14, int(math.Round(20*scale))))
	ink := color.NRGBA{R: 248, G: 249, B: 251, A: 255}
	muted := color.NRGBA{R: 224, G: 230, B: 238, A: 220}

	if leftText != "" {
		fScore, err := s.renderFace(math.Max(13, 18*scale))
		if err != nil {
			return err
		}
		defer fScore.Close()
		drawLeftText(dst, fScore, leftText, margin, textBand, ink)
	}
	if rightText != "" {
		fMeta, err := s.renderFace(math.Max(11, 14*scale))
		if err != nil {
			return err
		}
		defer fMeta.Close()
		drawRightText(dst, fMeta, rightText, w-margin, textBand, muted)
	}
	// Proportional score progress track along the bottom edge.
	trackH := max(4, int(math.Round(6*scale)))
	trackY := h - max(8, int(math.Round(12*scale))) - trackH
	trackW := w - 2*margin
	trackRect := image.Rect(margin, trackY, margin+trackW, trackY+trackH)
	rounded(dst, trackRect, trackH/2, color.NRGBA{R: 255, G: 255, B: 255, A: 50})
	fillFrac := math.Max(0, math.Min(1, elements.NumericScore/10.0))
	if fillFrac > 0 {
		fillW := max(trackH, int(math.Round(float64(trackW)*fillFrac)))
		rounded(dst, image.Rect(margin, trackY, margin+fillW, trackY+trackH), trackH/2, scoreColor)
	}
	return nil
}

func (s *Service) paintMinimalistRating(dst *image.RGBA, elements PosterElements, cfg Settings, scoreColor color.NRGBA, scale float64) error {
	var parts []string
	if elements.Year > 0 {
		parts = append(parts, fmt.Sprint(elements.Year))
	}
	if rt := primaryRatingText(elements, cfg); rt != "" {
		parts = append(parts, rt)
	}
	if cfg.ShowAgeRating() && elements.ContentRating != "" {
		parts = append(parts, elements.ContentRating)
	}
	if len(parts) == 0 {
		return nil
	}
	line := strings.Join(parts, "  ·  ")
	face, err := s.renderFace(math.Max(12, 16.5*scale))
	if err != nil {
		return err
	}
	defer face.Close()
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	band := image.Rect(0, h-max(34, int(math.Round(46*scale))), w, h-max(8, int(math.Round(12*scale))))
	drawCenteredTextWithShadow(dst, face, line, band, scoreColor)
	return nil
}

func (s *Service) paintCleanRating(dst *image.RGBA, elements PosterElements, cfg Settings, scoreColor color.NRGBA, scale float64) error {
	scoreText := primaryRatingText(elements, cfg)
	rightText := strings.Join(elements.DetailParts, " · ")
	if scoreText == "" && rightText == "" {
		return nil
	}
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	margin := max(16, int(math.Round(26*scale)))
	band := image.Rect(margin, h-max(42, int(math.Round(54*scale))), w-margin, h-max(10, int(math.Round(14*scale))))

	if scoreText != "" {
		fScore, err := s.renderFace(math.Max(16, 25*scale))
		if err != nil {
			return err
		}
		defer fScore.Close()
		drawLeftTextWithShadow(dst, fScore, scoreText, margin, band, scoreColor)
	}
	if rightText != "" {
		fMeta, err := s.renderFace(math.Max(11, 15*scale))
		if err != nil {
			return err
		}
		defer fMeta.Close()
		drawRightTextWithShadow(dst, fMeta, strings.ToUpper(rightText), w-margin, band, color.NRGBA{R: 240, G: 244, B: 248, A: 240})
	}
	return nil
}

func primaryRatingText(elements PosterElements, cfg Settings) string {
	if !cfg.Ratings {
		return ""
	}
	if len(elements.RatingLabels) > 0 {
		if cfg.RatingStyle == "combined" {
			label := elements.RatingLabels[0]
			if !cfg.HideDenominator && !strings.Contains(label, "/") {
				return label + "/10"
			}
			return label
		}
		return strings.Join(elements.RatingLabels, " · ")
	}
	if elements.NumericScore > 0 {
		if cfg.HideDenominator {
			return fmt.Sprintf("%.1f", elements.NumericScore)
		}
		return fmt.Sprintf("%.1f/10", elements.NumericScore)
	}
	return ""
}

func sanitizeLabel(label string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 {
			return -1
		}
		return r
	}, label))
}

func baselineY(face font.Face, rect image.Rectangle) int {
	m := face.Metrics()
	return rect.Min.Y + (rect.Dy()-m.Height.Ceil())/2 + m.Ascent.Ceil()
}

func drawCenteredText(dst *image.RGBA, face font.Face, text string, rect image.Rectangle, ink color.NRGBA) {
	tw := font.MeasureString(face, text).Ceil()
	dot := fixed.P(rect.Min.X+(rect.Dx()-tw)/2, baselineY(face, rect))
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}

func drawCenteredTextWithShadow(dst *image.RGBA, face font.Face, text string, rect image.Rectangle, ink color.NRGBA) {
	tw := font.MeasureString(face, text).Ceil()
	dot := fixed.P(rect.Min.X+(rect.Dx()-tw)/2, baselineY(face, rect))
	sh := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{A: 210}), Face: face, Dot: dot.Add(fixed.P(0, 2))}
	sh.DrawString(text)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}

func drawLeftText(dst *image.RGBA, face font.Face, text string, x int, rect image.Rectangle, ink color.NRGBA) {
	dot := fixed.P(x, baselineY(face, rect))
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}

func drawLeftTextWithShadow(dst *image.RGBA, face font.Face, text string, x int, rect image.Rectangle, ink color.NRGBA) {
	dot := fixed.P(x, baselineY(face, rect))
	sh := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{A: 210}), Face: face, Dot: dot.Add(fixed.P(0, 2))}
	sh.DrawString(text)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}

func drawRightText(dst *image.RGBA, face font.Face, text string, rightX int, rect image.Rectangle, ink color.NRGBA) {
	tw := font.MeasureString(face, text).Ceil()
	dot := fixed.P(rightX-tw, baselineY(face, rect))
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}

func drawRightTextWithShadow(dst *image.RGBA, face font.Face, text string, rightX int, rect image.Rectangle, ink color.NRGBA) {
	tw := font.MeasureString(face, text).Ceil()
	dot := fixed.P(rightX-tw, baselineY(face, rect))
	sh := font.Drawer{Dst: dst, Src: image.NewUniform(color.NRGBA{A: 210}), Face: face, Dot: dot.Add(fixed.P(0, 2))}
	sh.DrawString(text)
	d := font.Drawer{Dst: dst, Src: image.NewUniform(ink), Face: face, Dot: dot}
	d.DrawString(text)
}
