package overlays

import (
	"bytes"
	"embed"
	"errors"
	"image"
	"image/draw"
	"math"
	"slices"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
)

// DesignLayers holds exact, editable geometry for the Studio's built-in
// layers. A design that sets a part draws that layer by these numbers;
// anything left nil keeps the layer's automatic Studio look, so existing
// designs render exactly as before.
//
// Sizes are fractions of the poster: x and widths of its width, y and
// heights of its height, unless a field says otherwise.
type DesignLayers struct {
	// Font is the label font for every text the layers draw.
	Font        string          `json:"font,omitempty"`
	Logo        *LogoBox        `json:"logo,omitempty"`
	TitleText   *TitleTextStyle `json:"titleText,omitempty"`
	TopShade    *ShadeBand      `json:"topShade,omitempty"`
	BottomShade *ShadeBand      `json:"bottomShade,omitempty"`
	// ShadeOnOriginal allows broad shade bands on fallback artwork with a printed title.
	ShadeOnOriginal bool        `json:"shadeOnOriginal,omitempty"`
	Info            *InfoLine   `json:"info,omitempty"`
	Sash            *SashLayer  `json:"sash,omitempty"`
	Notch           *NotchLayer `json:"notch,omitempty"`
	Marks           *MarksLayer `json:"marks,omitempty"`
	// Tint is how the poster's own colour is picked, for any part that uses
	// it. Nil picks with the defaults.
	Tint *TintLayer `json:"tint,omitempty"`
	// ArtGain dims the art itself before anything is drawn; 0 or 1 leaves it.
	ArtGain float64 `json:"artGain,omitempty"`
}

// LogoBox fits the title logo, trimmed to its visible pixels, inside
// MaxWidth x MaxHeight, centred across the poster.
type LogoBox struct {
	MaxWidth  float64 `json:"maxWidth"`
	MaxHeight float64 `json:"maxHeight"`
	// Bottom is the distance of the logo line from the poster's bottom.
	Bottom float64 `json:"bottom"`
	// Anchor "bottom" stands the logo on that line; "center" centres it in
	// the tallest logo box (CapHeight) that ends on the line.
	Anchor string `json:"anchor,omitempty"`
	// CapHeight is the tallest a logo may be. It also sizes the "center"
	// box.
	CapHeight float64 `json:"capHeight,omitempty"`
	// Shadow lifts the logo off the art: "soft", "strong" or "wide".
	Shadow string `json:"shadow,omitempty"`
}

// ShadeBand darkens or tints from one poster edge inward.
type ShadeBand struct {
	Height  float64 `json:"height"`
	Opacity float64 `json:"opacity"` // at the edge
	// Curve shapes the fade: strength at the edge times 1 - (1 - t)^Curve,
	// with t running from the band's inner end (0) to the edge (1).
	// 1 is a straight fade.
	Curve float64 `json:"curve,omitempty"`
	// Tint "poster" takes the colour from the art; empty is black.
	Tint string `json:"tint,omitempty"`
	// Fade "smooth" eases in and out in place of Curve.
	Fade string `json:"fade,omitempty"`
	// Frost softens the art under the band, more toward the edge.
	Frost float64 `json:"frost,omitempty"`
	// WithRibbon draws the band only when the ribbon layer shows.
	WithRibbon bool `json:"withRibbon,omitempty"`
	// PlainWithRibbon turns a coloured band black, with its Curve and no
	// frost, while the ribbon layer shows.
	PlainWithRibbon bool `json:"plainWithRibbon,omitempty"`
}

const logoDefaultCapHeight = 170.0 / 750.0

// designLayersRendererVersion changes whenever an exact layer's pixels do.
const designLayersRendererVersion = 6

func cloneDesignLayers(l *DesignLayers) *DesignLayers {
	if l == nil {
		return nil
	}
	out := *l
	if l.Logo != nil {
		v := *l.Logo
		out.Logo = &v
	}
	if l.TitleText != nil {
		v := *l.TitleText
		out.TitleText = &v
	}
	if l.TopShade != nil {
		v := *l.TopShade
		out.TopShade = &v
	}
	if l.BottomShade != nil {
		v := *l.BottomShade
		out.BottomShade = &v
	}
	if l.Sash != nil {
		v := *l.Sash
		if l.Sash.Colors != nil {
			c := *l.Sash.Colors
			v.Colors = &c
		}
		out.Sash = &v
	}
	if l.Info != nil {
		v := *l.Info
		v.Fields = slices.Clone(v.Fields)
		v.Palette = slices.Clone(v.Palette)
		if v.Plate != nil {
			p := *v.Plate
			p.Glass = cloneGlass(p.Glass)
			v.Plate = &p
		}
		out.Info = &v
	}
	out.Notch = cloneNotchLayer(l.Notch)
	if l.Marks != nil {
		v := *l.Marks
		out.Marks = &v
	}
	if l.Tint != nil {
		v := *l.Tint
		out.Tint = &v
	}
	return &out
}

func normalizeDesignLayers(l *DesignLayers) *DesignLayers {
	if l == nil {
		return nil
	}
	out := cloneDesignLayers(l)
	out.Font = strings.ToLower(strings.TrimSpace(out.Font))
	if out.TitleText != nil {
		out.TitleText.normalize()
	}
	if b := out.Logo; b != nil {
		b.Anchor = strings.ToLower(strings.TrimSpace(b.Anchor))
		if b.Anchor == "" {
			b.Anchor = "center"
		}
		if b.CapHeight == 0 {
			b.CapHeight = logoDefaultCapHeight
		}
		b.Shadow = strings.ToLower(strings.TrimSpace(b.Shadow))
	}
	if out.Info != nil {
		normalizeInfoLine(out.Info)
	}
	if out.Sash != nil {
		normalizeSashLayer(out.Sash)
	}
	if out.Notch != nil {
		normalizeNotchLayer(out.Notch)
	}
	if out.Marks != nil {
		normalizeMarksLayer(out.Marks)
	}
	if out.Tint != nil {
		normalizeTintLayer(out.Tint)
	}
	for _, band := range []*ShadeBand{out.TopShade, out.BottomShade} {
		if band != nil {
			if band.Fade = strings.ToLower(strings.TrimSpace(band.Fade)); band.Fade == "curve" {
				band.Fade = ""
			}
			band.Tint = strings.ToLower(strings.TrimSpace(band.Tint))
			if band.Curve == 0 {
				band.Curve = 1
			}
		}
	}
	return out
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func inRange(v, lo, hi float64) bool { return finite(v) && v >= lo && v <= hi }

func validateDesignLayers(l *DesignLayers) error {
	if l == nil {
		return nil
	}
	if l.Font != "" {
		if !labelFontKnown(l.Font) {
			return errLabelFont
		}
	}
	if l.ArtGain != 0 && !inRange(l.ArtGain, .5, 1) {
		return errors.New("art gain is out of range")
	}
	if l.TitleText != nil && !l.TitleText.valid() {
		return errors.New("title text style is out of range")
	}
	if l.Notch != nil {
		if err := validateNotchLayer(l.Notch); err != nil {
			return err
		}
	}
	if l.Marks != nil {
		if err := validateMarksLayer(l.Marks); err != nil {
			return err
		}
	}
	if l.Tint != nil {
		if err := validateTintLayer(l.Tint); err != nil {
			return err
		}
	}
	if b := l.Logo; b != nil {
		if _, ok := logoShadows[b.Shadow]; b.Shadow != "" && !ok {
			return errors.New("logo shadow is not valid")
		}
		if !inRange(b.MaxWidth, .05, 1.5) || !inRange(b.MaxHeight, .02, 1) || !inRange(b.Bottom, 0, 1) ||
			!inRange(b.CapHeight, .02, 1) || (b.Anchor != "center" && b.Anchor != "bottom") {
			return errors.New("logo box is out of range")
		}
	}
	if l.Info != nil {
		if err := validateInfoLine(l.Info); err != nil {
			return err
		}
	}
	if l.Sash != nil {
		if err := validateSashLayer(l.Sash); err != nil {
			return err
		}
	}
	for _, band := range []*ShadeBand{l.TopShade, l.BottomShade} {
		if band == nil {
			continue
		}
		if !inRange(band.Height, 0, 1) || !inRange(band.Opacity, 0, 1) || !inRange(band.Curve, .2, 4) ||
			(band.Tint != "" && band.Tint != "poster") ||
			(band.Fade != "" && band.Fade != "smooth") || !inRange(band.Frost, 0, 1) {
			return errors.New("shade band is out of range")
		}
	}
	return nil
}

// Label fonts are Bold instances built by
// scripts/fonts/build_poster_label_fonts.py from Google Fonts sources,
// each with its hinted advance table (.adv) and OFL licence.
//
//go:embed labelfonts/*.ttf labelfonts/*.adv
var labelFontFS embed.FS

// LabelFont is a font a design may pick for its layer text.
type LabelFont struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Licence string `json:"licence"`
}

var labelFontList = []LabelFont{
	{ID: "inter", Label: "Inter", Licence: "SIL Open Font License 1.1"},
	{ID: "barlowcondensed", Label: "Barlow Condensed", Licence: "SIL Open Font License 1.1"},
	{ID: "montserrat", Label: "Montserrat", Licence: "SIL Open Font License 1.1"},
	{ID: "oswald", Label: "Oswald", Licence: "SIL Open Font License 1.1"},
	{ID: "rubik", Label: "Rubik", Licence: "SIL Open Font License 1.1"},
	{ID: "spacegrotesk", Label: "Space Grotesk", Licence: "SIL Open Font License 1.1"},
}

// LabelFonts lists the label fonts, in menu order.
func LabelFonts() []LabelFont { return slices.Clone(labelFontList) }

func labelFontKnown(key string) bool {
	return slices.ContainsFunc(labelFontList, func(f LabelFont) bool { return f.ID == key })
}

func labelFontFile(key, ext string) []byte {
	if !labelFontKnown(key) {
		return nil
	}
	b, _ := labelFontFS.ReadFile("labelfonts/" + key + "-bold" + ext)
	return b
}

var labelFontCache sync.Map // key -> *opentype.Font

func parsedLabelFont(key string) (*opentype.Font, error) {
	if f, ok := labelFontCache.Load(key); ok {
		return f.(*opentype.Font), nil
	}
	data := labelFontFile(key, ".ttf")
	if data == nil {
		return nil, errLabelFont
	}
	f, err := opentype.Parse(data)
	if err != nil {
		return nil, err
	}
	actual, _ := labelFontCache.LoadOrStore(key, f)
	return actual.(*opentype.Font), nil
}

// labelFace opens a face of the design's label font at size pixels.
// Unhinted, so glyphs keep their outline positions at any size.
func (s *Service) labelFace(l *DesignLayers, size float64) (font.Face, error) {
	if l == nil || l.Font == "" {
		return s.renderFace(size)
	}
	f, err := parsedLabelFont(l.Font)
	if err != nil {
		return nil, err
	}
	options := opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone}
	face, err := opentype.NewFace(f, &options)
	if err != nil {
		return nil, err
	}
	return posterFace{Face: face, source: f, options: options}, nil
}

// paintShadeBands paints the top and bottom bands over under, the poster
// so far. hasRibbon reports whether the ribbon layer shows, for bands drawn
// only with it.
func paintShadeBands(dst, under *image.RGBA, l *DesignLayers, art *artColors, hasRibbon bool) {
	shown := func(band *ShadeBand) *ShadeBand {
		if band == nil || (band.WithRibbon && !hasRibbon) {
			return nil
		}
		v := *band
		if v.PlainWithRibbon && hasRibbon {
			v.Tint, v.Fade, v.Frost = "", "", 0
		}
		return &v
	}
	top, bottom := shown(l.TopShade), shown(l.BottomShade)
	// Two coloured bands share the bottom one's colour.
	if top != nil {
		from, to := 0.0, top.Height
		if bottom != nil && bottom.Tint == "poster" {
			from, to = 1-bottom.Height, 1
		}
		paintShadeBand(dst, under, *top, true, art, from, to)
	}
	if bottom != nil {
		paintShadeBand(dst, under, *bottom, false, art, 1-bottom.Height, 1)
	}
}

// paintShadeBand paints one band. A coloured one reads its colour from the
// art between from and to, as shares of the height.
func paintShadeBand(dst, under *image.RGBA, band ShadeBand, top bool, art *artColors, from, to float64) {
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	depth := band.Height * float64(h)
	if depth <= 0 || band.Opacity <= 0 {
		return
	}
	var left, right rgbf
	tinted := band.Tint == "poster"
	if tinted {
		left, right = art.shades(from, to)
	}
	curve := band.Curve
	if curve == 0 {
		curve = 1
	}
	rows := min(h, int(math.Ceil(depth)))
	rowAt := func(i int) int {
		if top {
			return b.Min.Y + i
		}
		return b.Max.Y - 1 - i
	}
	var frost *frostedArt
	if band.Frost > 0 {
		area := image.Rect(b.Min.X, b.Min.Y, b.Max.X, b.Min.Y+rows)
		if !top {
			area = image.Rect(b.Min.X, b.Max.Y-rows, b.Max.X, b.Max.Y)
		}
		frost = newFrostedArt(under, area, 100*band.Frost*float64(w)/500)
	}
	for i := range rows {
		t := 1 - float64(i)/depth
		if t <= 0 {
			continue
		}
		shape := 1 - math.Pow(1-t, curve)
		if band.Fade == "smooth" {
			shape = t * t * (3 - 2*t)
		}
		y := rowAt(i)
		p := dst.PixOffset(b.Min.X, y)
		if !tinted && frost == nil {
			layRow(dst, p, w, math.Round(band.Opacity*255*shape))
			continue
		}
		alpha := band.Opacity * shape
		for x := range w {
			fog := left.mix(right, (float64(x)+.5)/float64(w))
			if frost == nil {
				layPixel(dst, p+x*4, fog, alpha)
				continue
			}
			c := frost.at(b.Min.X+x, y, t*t*t)
			if tinted {
				// Bright art showing through a coloured band would swallow
				// light text, so what is left of it is held down.
				level := (.299*c[0] + .587*c[1] + .114*c[2]) * (1 - band.Opacity)
				keep := 1.0
				if level > 0 {
					keep = min(1, max(.125, .0125/level))
				}
				c = c.mix(rgbf{}, (1-keep)*shape)
			}
			layPixel(dst, p+x*4, c.mix(fog, alpha), 1)
		}
	}
}

// layRow darkens a row of n pixels by a/255.
func layRow(dst *image.RGBA, p, n int, a float64) {
	k := uint32(a)
	if k == 0 {
		return
	}
	row := dst.Pix[p : p+n*4]
	for x := 0; x < len(row); x += 4 {
		for c := range 3 {
			row[x+c] = uint8((uint32(row[x+c])*(255-k) + 127) / 255)
		}
		row[x+3] = uint8(k + (uint32(row[x+3])*(255-k)+127)/255)
	}
}

// frostedArt is an area of a poster at a ladder of blurs, read at any blur
// between none and the widest.
type frostedArt struct {
	widest float64
	sigmas []float64
	steps  []*softened
}

func newFrostedArt(img *image.RGBA, area image.Rectangle, widest float64) *frostedArt {
	f := &frostedArt{widest: widest, sigmas: []float64{0}}
	for s := widest / 16; s < widest*1.01; s *= 2 {
		f.sigmas = append(f.sigmas, s)
	}
	for _, s := range f.sigmas {
		f.steps = append(f.steps, soften(img, area, s))
	}
	return f
}

// at reads pixel (x, y) blurred by the share amount of the widest blur.
func (f *frostedArt) at(x, y int, amount float64) rgbf {
	want := amount * f.widest
	for i := 1; i < len(f.sigmas); i++ {
		if want <= f.sigmas[i] || i == len(f.sigmas)-1 {
			lo, hi := f.sigmas[i-1], f.sigmas[i]
			return f.steps[i-1].at(x, y).mix(f.steps[i].at(x, y), min(1, max(0, (want-lo)/(hi-lo))))
		}
	}
	return f.steps[0].at(x, y)
}

// logoShadows are a soft black copy of the logo: blur and drop in pixels on
// a 500-wide poster, strength before it is capped, and the cap.
var logoShadows = map[string][4]float64{
	"soft":   {9, 5, .8, .8},
	"strong": {22, 4, 2.5, .95},
	"wide":   {38, 0, .7, .7},
}

func paintLogoShadow(dst, logo *image.RGBA, kind string) {
	v, ok := logoShadows[kind]
	if !ok {
		return
	}
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	k := float64(w) / 500
	// The shadow has no detail to lose, so it is made at a quarter size.
	const f = 4
	sw, sh := (w+f-1)/f, (h+f-1)/f
	mask := make([]float64, sw*sh)
	for y := range h {
		for x := range w {
			mask[y/f*sw+x/f] += float64(logo.Pix[logo.PixOffset(b.Min.X+x, b.Min.Y+y)+3]) / (255 * f * f)
		}
	}
	mask = blurPlane(mask, sw, sh, v[0]*k/f)
	at := func(x, y int) float64 { return mask[min(max(y, 0), sh-1)*sw+min(max(x, 0), sw-1)] }
	for y := range h {
		fy := (float64(y)-v[1]*k+.5)/f - .5
		y0 := int(math.Floor(fy))
		ty := fy - float64(y0)
		for x := range w {
			fx := (float64(x)+.5)/f - .5
			x0 := int(math.Floor(fx))
			tx := fx - float64(x0)
			a := (at(x0, y0)*(1-tx)+at(x0+1, y0)*tx)*(1-ty) + (at(x0, y0+1)*(1-tx)+at(x0+1, y0+1)*tx)*ty
			layPixel(dst, dst.PixOffset(b.Min.X+x, b.Min.Y+y), rgbf{}, min(v[3], a*v[2]))
		}
	}
}

// dimArt multiplies the art by gain.
func dimArt(img *image.RGBA, gain float64) {
	if gain <= 0 || gain >= 1 {
		return
	}
	var table [256]uint8
	for i := range table {
		table[i] = uint8(float64(i)*gain + .5)
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row := img.Pix[img.PixOffset(b.Min.X, y):]
		for x := 0; x < b.Dx()*4; x += 4 {
			row[x], row[x+1], row[x+2] = table[row[x]], table[row[x+1]], table[row[x+2]]
		}
	}
}

// paintLogoBox draws the logo trimmed to its visible pixels and fitted to box.
func paintLogoBox(dst *image.RGBA, logoBytes []byte, box LogoBox) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(logoBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 20_000_000 {
		return
	}
	src, _, err := image.Decode(bytes.NewReader(logoBytes))
	if err != nil {
		return
	}
	paintLogoBoxImage(dst, src, box)
}

func paintLogoBoxImage(dst *image.RGBA, src image.Image, box LogoBox) {
	ink := alphaBounds(toRGBA(src))
	if ink.Empty() {
		return
	}
	W, H := float64(dst.Bounds().Dx()), float64(dst.Bounds().Dy())
	capH := box.CapHeight
	if capH == 0 {
		capH = logoDefaultCapHeight
	}
	maxW, maxH := box.MaxWidth*W, math.Min(box.MaxHeight, capH)*H
	ratio := math.Min(maxW/float64(ink.Dx()), maxH/float64(ink.Dy()))
	tw := max(1, int(math.Round(float64(ink.Dx())*ratio)))
	th := max(1, int(math.Round(float64(ink.Dy())*ratio)))
	line := (1 - box.Bottom) * H
	var top int
	if box.Anchor == "bottom" {
		top = int(math.Round(line)) - th
	} else {
		top = int(math.Round(line - capH*H/2 - float64(th)/2))
	}
	left := (int(W) - tw) / 2
	rect := image.Rect(left, top, left+tw, top+th).Add(dst.Bounds().Min)
	if box.Shadow != "" {
		logo := image.NewRGBA(dst.Bounds())
		xdraw.CatmullRom.Scale(logo, rect, src, ink, draw.Src, nil)
		paintLogoShadow(dst, logo, box.Shadow)
	}
	xdraw.CatmullRom.Scale(dst, rect, src, ink, draw.Over, nil)
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok {
		return rgba
	}
	out := image.NewRGBA(src.Bounds())
	draw.Draw(out, out.Bounds(), src, src.Bounds().Min, draw.Src)
	return out
}
