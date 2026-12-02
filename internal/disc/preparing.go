package disc

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

var preparingStills sync.Map

func preparingState(viewport Viewport, still string) DiscState {
	w, h := preparingDimensions(viewport)
	return DiscState{
		Mode: Scene, Preparing: true, ProgressHint: "opening_disc",
		Scene: &MenuScene{
			ID: "preparing", Width: w, Height: h, Aspect: aspect(w, h),
			Background: &MenuBackground{Kind: "still", URL: still},
			Layers:     []MenuLayer{}, Buttons: []MenuButton{},
		},
	}
}

func preparingDimensions(viewport Viewport) (int, int) {
	w, h := viewport.Width, viewport.Height
	// The placeholder is scaled to the viewport by the client, so half of 1080p
	// is plenty and keeps the first render of each size cheap.
	if w > 960 {
		h = max(1, h*960/w)
		w = 960
	}
	if h > 540 {
		w = max(1, w*540/h)
		h = 540
	}
	return max(1, w), max(1, h)
}

func aspect(w, h int) string {
	if w*3 == h*4 {
		return "4:3"
	}
	return "16:9"
}

func preparingStill(viewport Viewport) ([]byte, error) {
	w, h := preparingDimensions(viewport)
	key := [2]int{w, h}
	if cached, ok := preparingStills.Load(key); ok {
		return cached.([]byte), nil
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 12, G: 16, B: 24, A: 255}), image.Point{}, draw.Src)
	face := basicfont.Face7x13
	label := "Opening disc..."
	width := font.MeasureString(face, label).Ceil()
	text := image.NewRGBA(image.Rect(0, 0, width, 13))
	d := font.Drawer{
		Dst: text, Src: image.NewUniform(color.RGBA{R: 235, G: 238, B: 244, A: 255}), Face: face,
		Dot: fixed.P(0, 11),
	}
	d.DrawString(label)
	scale := 4
	if h >= 540 {
		scale = 5
	}
	tw, th := width*scale, 13*scale
	target := image.Rect((w-tw)/2, (h-th)/2, (w+tw)/2, (h+th)/2)
	xdraw.NearestNeighbor.Scale(img, target, text, text.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	// A flat placeholder compresses well at the fastest level; the default level
	// spent hundreds of milliseconds on slow hosts inside the create request.
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, img); err != nil {
		return nil, err
	}
	data := out.Bytes()
	preparingStills.Store(key, data)
	return data, nil
}
