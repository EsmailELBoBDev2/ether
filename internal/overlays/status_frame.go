package overlays

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/contentrating"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/rowtext"
	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

type StatusFrame struct {
	Enabled   bool   `json:"enabled"`
	Thickness int    `json:"thickness"`
	Radius    int    `json:"radius"`
	Shadow    bool   `json:"shadow"`
	Banner    string `json:"banner"`
	Coming    string `json:"coming,omitempty"`
	Expected  string `json:"expected,omitempty"`
	Waiting   string `json:"waiting,omitempty"`
	New       string `json:"new,omitempty"`
}

func (f *StatusFrame) active() bool { return f != nil && f.Enabled }

func (f *StatusFrame) validate() error {
	if !f.active() {
		return nil
	}
	if f.Thickness < 2 || f.Thickness > 24 || f.Radius < 0 || f.Radius > 48 {
		return errors.New("invalid status frame size")
	}
	if f.Banner != "top" && f.Banner != "bottom" {
		return errors.New("invalid status frame banner position")
	}
	for _, c := range []string{f.Coming, f.Expected, f.Waiting, f.New} {
		if c != "" && !validHexColor(c) {
			return errors.New("invalid status frame color")
		}
	}
	return nil
}

type frameEvidenceKey struct{}

type frameEvidence struct {
	awaiting map[core.RatingKey]bool
	playable map[core.RatingKey]bool
}

func (s *Service) withFrameEvidence(ctx context.Context, titles []core.Title) context.Context {
	if s.o.ReleaseEvidence == nil || ctx.Value(frameEvidenceKey{}) != nil {
		return ctx
	}
	cfg, _ := s.resolvedSettings(ctx)
	if cfg.StatusFrame.active() {
		awaiting, playable := s.o.ReleaseEvidence(ctx, titles)
		return context.WithValue(ctx, frameEvidenceKey{}, frameEvidence{awaiting, playable})
	}
	return ctx
}

type frameMark struct {
	Label    string
	Fallback string
	Color    string
}

func messageText(source, locale string) string {
	return rowtext.Template(source).Render(locale, source)
}

var weekdays = [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}

func releaseDateLabel(date, now time.Time, locale string) string {
	year, month, day := now.Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	y, m, d := date.Date()
	releaseDay := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	if !releaseDay.Before(today) && !releaseDay.After(today.AddDate(0, 0, 7)) {
		return messageText(weekdays[releaseDay.Weekday()], locale)
	}
	if locale == "en" {
		return date.Format("Jan 2")
	}
	if strings.HasPrefix(locale, "zh") || locale == "ja" || locale == "ko" {
		return date.Format("01/02")
	}
	return date.Format("02/01")
}

func ReleaseDateLabel(date, now time.Time, lang string) string {
	locale := rowtext.Locale(lang)
	return rowtext.Template("Releases {date}", "date", releaseDateLabel(date, now, locale)).
		Render(locale, "Releases "+releaseDateLabel(date, now, "en"))
}

func (f *StatusFrame) mark(t *core.Title, now time.Time, state frameEvidence, lang string) *frameMark {
	if !f.active() || (t.Type != core.TypeMovie && t.Type != core.TypeShow) || t.Key.IsPluginKey() {
		return nil
	}
	locale := rowtext.Locale(lang)
	mark := func(source, configured, standard string) *frameMark {
		if configured == "" {
			configured = standard
		}
		return &frameMark{messageText(source, locale), source, configured}
	}
	expected := func(date time.Time) *frameMark {
		result := mark("Expected {date}", f.Expected, "#C62542")
		result.Fallback = "Expected " + releaseDateLabel(date, now, "en")
		result.Label = rowtext.Template("Expected {date}", "date", releaseDateLabel(date, now, locale)).
			Render(locale, result.Fallback)
		return result
	}
	if !state.playable[t.Key] {
		if t.IsFutureRelease(now) {
			if !t.Released.After(now.AddDate(0, 0, 7)) {
				return expected(t.Released)
			}
			return mark("Coming soon", f.Coming, "#C62542")
		}
		if state.awaiting[t.Key] {
			if t.HomeReleased.After(now) {
				return expected(t.HomeReleased)
			}
			return mark("Not available yet", f.Waiting, "#7738A3")
		}
	}
	if added := time.Unix(t.CatalogAddedAt, 0); t.CatalogAddedAt > 0 && !added.After(now) && now.Before(added.AddDate(0, 0, 7)) && t.IsReleased(now) {
		return mark("Newly added", f.New, "#116C57")
	}
	return nil
}

func numericAge(label, country string) string {
	age := -1
	if country == "" || country == "US" {
		switch strings.ToUpper(label) {
		case "R", "TV-MA", "NC-17":
			age = 17
		case "TV-14":
			age = 14
		case "TV-Y7", "TV-Y7-FV":
			age = 7
		}
	}
	if age < 0 {
		for _, field := range strings.FieldsFunc(label, func(r rune) bool { return !unicode.IsDigit(r) }) {
			if n, err := strconv.Atoi(field); err == nil && n <= 21 {
				age = n
				break
			}
		}
	}
	if age < 0 {
		age = contentrating.Parse(contentrating.Qualify(country, label)).Level.Age()
	}
	if age < 0 {
		return label
	}
	return fmt.Sprintf("%d+", age)
}

func (s *Service) paintStatusFrame(dst *image.RGBA, f *StatusFrame, mark *frameMark, sc func(float64) int, scale float64) error {
	bounds := dst.Bounds()
	thickness, radius := sc(float64(f.Thickness)), min(bounds.Dx()/2, bounds.Dy()/2, int(float64(f.Radius)*scale))
	ink := parseHexAccent(mark.Color)
	if f.Shadow {
		for i, alpha := range []uint8{65, 38, 15} {
			inset := thickness + i*sc(2)
			drawRoundedFrame(dst, bounds.Inset(inset), max(0, radius-inset), sc(2), color.NRGBA{A: alpha})
		}
	}
	drawRoundedFrame(dst, bounds, radius, thickness, ink)
	// Keep the top-left clear for rank artwork, including small pill badges.
	left := max(sc(75), radius)
	right := max(sc(36), radius)
	band := image.Rect(bounds.Min.X+left, bounds.Min.Y, bounds.Max.X-right, bounds.Min.Y+sc(39))
	if f.Banner == "bottom" {
		band = band.Add(image.Pt(0, bounds.Dy()-band.Dy()))
	}
	if band.Empty() {
		return nil
	}
	rounded(dst, band, sc(8), ink)
	join := band
	if f.Banner == "bottom" {
		join.Min.Y = join.Max.Y - thickness
	} else {
		join.Max.Y = join.Min.Y + thickness
	}
	draw.Draw(dst, join, image.NewUniform(ink), image.Point{}, draw.Over)

	label := strings.ToUpper(mark.Label)
	gap := fixed.Int26_6(48 * scale)
	for size := max(8, 22*scale); size >= 4; size-- {
		face, text, err := s.ribbonFace(size, label, strings.ToUpper(mark.Fallback))
		if err != nil {
			return err
		}
		width := fixed.Int26_6(0)
		runes := []rune(text)
		for _, r := range runes {
			advance, _ := face.GlyphAdvance(r)
			width += advance
		}
		width += fixed.Int26_6(max(0, len(runes)-1)) * gap
		if width.Ceil() <= band.Dx()-2*sc(10) && face.Metrics().Height.Ceil() <= band.Dy() {
			fg := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
			linear := func(c uint8) float64 {
				v := float64(c) / 255
				if v <= .04045 {
					return v / 12.92
				}
				return math.Pow((v+.055)/1.055, 2.4)
			}
			if .2126*linear(ink.R)+.7152*linear(ink.G)+.0722*linear(ink.B) > .179 {
				fg = color.NRGBA{A: 255}
			}
			d := font.Drawer{Dst: dst, Src: image.NewUniform(fg), Face: face,
				Dot: fixed.P(band.Min.X+(band.Dx()-width.Ceil())/2, baselineY(face, band))}
			for _, r := range runes {
				d.DrawString(string(r))
				d.Dot.X += gap
			}
			face.Close()
			break
		}
		face.Close()
	}
	return nil
}
