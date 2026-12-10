package mediabrowser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	kitimages "github.com/braedonsaunders/ether/internal/frontend/kit/images"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
)

func (i *instance) trickplayImage(w http.ResponseWriter, r *http.Request) {
	tiles, ok := i.host.Sessions.(frontend.TrickplayTiles)
	if !ok {
		http.NotFound(w, r)
		return
	}
	viewer, _, err := i.viewer(r)
	if err != nil || viewer == nil {
		http.Error(w, "Unauthorized", 401)
		return
	}
	key, err := ids.ParseRatingKeyGUID(r.PathValue("id"))
	if err != nil || key == 0 {
		http.NotFound(w, r)
		return
	}
	width, err := strconv.Atoi(r.PathValue("width"))
	if err != nil || width <= 0 {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimSuffix(strings.ToLower(r.PathValue("name")), ".jpg")
	index, err := strconv.Atoi(name)
	if err != nil || index < 0 {
		http.NotFound(w, r)
		return
	}
	title, ok := i.authorizePlaybackItem(r, viewer, key)
	if !ok {
		http.NotFound(w, r)
		return
	}
	access := frontend.SessionAccess{Viewer: viewer, Device: device(r), Protocol: i.protocol}
	findroid := i.protocol == "jellyfin" && strings.EqualFold(access.Device.Client, "Findroid")
	offer, ok := tiles.TrickplayOffer(r.Context(), access, key)
	// A failed extraction can follow an advertised offer mid-prefetch.
	if (!ok && !(findroid && offer.Failed)) || offer.Width != width || offer.Columns <= 0 || offer.Rows <= 0 || offer.Count <= 0 {
		http.NotFound(w, r)
		return
	}
	last := (offer.Count - 1) / (offer.Columns * offer.Rows)
	// Findroid prefetches through ceil(count / cellsPerSheet), inclusively.
	// Replay the last sheet for that extra request so its prefetch can finish.
	if findroid && index == last+1 {
		index = last
	} else if index > last {
		http.NotFound(w, r)
		return
	}
	body, err := tiles.TrickplaySheet(r.Context(), access, key, index)
	if findroid && (errors.Is(err, frontend.ErrNotAvailable) || errors.Is(err, frontend.ErrNotFound) || err == nil && len(body) == 0) {
		body, err = i.findroidFallbackSheet(r, access, key, title, offer)
	}
	if errors.Is(err, frontend.ErrNotAvailable) {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Seek preview pending", http.StatusServiceUnavailable)
		return
	}
	if err != nil || len(body) == 0 {
		http.NotFound(w, r)
		return
	}
	// Sheets are re-validated, not cached blind: one can still be a partial
	// render. The ETag keeps a scrub from re-downloading unchanged tiles.
	if findroid {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", kitimages.Revalidate)
	}
	if !findroid && kitimages.NotModified(w, r, kitimages.ETag(body, "image/jpeg")) {
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// A cold source may have no decoded video frames yet. Keep each valid sheet
// decodable during Findroid's one-shot prefetch using the title's artwork.
func (i *instance) findroidFallbackSheet(r *http.Request, access frontend.SessionAccess, key frontend.RatingKey, title frontend.Title, offer frontend.TrickplayOffer) ([]byte, error) {
	cell := image.Rect(0, 0, offer.Width, offer.Height)
	canvas := image.NewRGBA(image.Rect(0, 0, cell.Dx()*offer.Columns, cell.Dy()*offer.Rows))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.RGBA{R: 24, G: 24, B: 24, A: 255}), image.Point{}, draw.Src)
	if img := i.findroidFallbackStill(r, access, key, title, offer); img != nil {
		for row := range offer.Rows {
			for col := range offer.Columns {
				point := image.Pt(col*cell.Dx(), row*cell.Dy()).Add(cell.Max.Sub(img.Bounds().Size()).Div(2))
				draw.Draw(canvas, image.Rectangle{Min: point, Max: point.Add(img.Bounds().Size())}, img, img.Bounds().Min, draw.Over)
			}
		}
	}
	var buf bytes.Buffer
	err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 80})
	return buf.Bytes(), err
}

func (i *instance) findroidFallbackStill(r *http.Request, access frontend.SessionAccess, key frontend.RatingKey, title frontend.Title, offer frontend.TrickplayOffer) image.Image {
	art := i.host.Artwork
	if art == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(frontend.WithoutArtworkMetadata(i.identityContext(r)), 100*time.Millisecond)
	defer cancel()
	req := frontend.ArtworkRequest{Viewer: access.Viewer, Device: access.Device, Item: key}
	transform := frontend.ArtworkTransform{Width: offer.Width, Height: offer.Height, Fit: true, Format: "jpeg"}
	images, _, err := art.List(ctx, req)
	if err == nil {
		for _, kind := range []string{frontend.ImageStill, frontend.ImageBackdrop, frontend.ImageThumb, frontend.ImagePoster} {
			for _, img := range images {
				if img.Kind != kind || ctx.Err() != nil {
					continue
				}
				data, _, err := art.Read(ctx, req, img, transform)
				if err == nil {
					if still, err := kitimages.DecodeRaster(data); err == nil && still.Bounds().Dx() <= offer.Width && still.Bounds().Dy() <= offer.Height {
						return still
					}
				}
			}
		}
	}
	if renderer := art.PosterRenderer(); renderer != nil {
		data, _, err := renderer.Title(r.Context(), frontend.TitlePoster{
			Key: r.PathValue("id"), Title: title.Title, Year: title.Year, Width: max(1, offer.Height*2/3),
		})
		if err == nil {
			if still, err := kitimages.DecodeRaster(data); err == nil && still.Bounds().Dx() <= offer.Width && still.Bounds().Dy() <= offer.Height {
				return still
			}
		}
	}
	return nil
}

func (i *instance) attachTrickplay(r *http.Request, viewer *frontend.Viewer, key frontend.RatingKey, dto map[string]any) {
	if viewer == nil {
		return
	}
	kind, _ := dto["Type"].(string)
	if kind != "Movie" && kind != "Episode" {
		return
	}
	tiles, ok := i.host.Sessions.(frontend.TrickplayTiles)
	if !ok {
		return
	}
	ctx := i.identityContext(r)
	offer, ok := tiles.TrickplayOffer(ctx, frontend.SessionAccess{Viewer: viewer, Device: device(r), Protocol: i.protocol}, key)
	if !ok && !offer.Failed {
		// Some apps fetch item detail only before playing. Advertise the
		// shape from the already-loaded runtime without resolving a release.
		duration, _ := dto["RunTimeTicks"].(int64)
		if source, configured := i.host.Sessions.(frontend.SourceTrickplay); configured &&
			duration <= frontend.TrickplayMaxDuration.Nanoseconds()/100 && source.SourceTrickplay(ctx, nil, false, nil) {
			offer, ok = frontend.DescribeTrickplay(time.Duration(duration)*100, 10*time.Second, 320)
		}
	}
	if !ok || offer.Width <= 0 || offer.Count <= 0 || offer.Interval <= 0 {
		return
	}
	sourceID := ids.RatingKeyGUID(key)
	if sources, ok := dto["MediaSources"].([]any); ok && len(sources) > 0 {
		if source, ok := sources[0].(map[string]any); ok {
			if id, ok := source["Id"].(string); ok && id != "" {
				sourceID = id
			}
		}
	}
	// Jellyfin BaseItemDto.Trickplay is Dictionary<string, Dictionary<int, TrickplayInfo>>
	// keyed by mediaSourceId -> width (stringified int) -> info.
	dto["Trickplay"] = map[string]any{
		sourceID: map[string]any{
			strconv.Itoa(offer.Width): map[string]any{
				"Width":          offer.Width,
				"Height":         offer.Height,
				"TileWidth":      offer.Columns,
				"TileHeight":     offer.Rows,
				"ThumbnailCount": offer.Count,
				"Interval":       offer.Interval.Milliseconds(),
				"Bandwidth":      offer.Bandwidth,
			},
		},
	}
}

func (i *instance) trickplayBIF(w http.ResponseWriter, r *http.Request) {
	indexes, supported := i.host.Sessions.(frontend.ItemTrickplayBIF)
	if !supported {
		http.NotFound(w, r)
		return
	}
	access, title, ok := i.trickplayItemAccess(w, r)
	if !ok {
		return
	}
	if raw := r.URL.Query().Get("Width"); raw != "" {
		width, err := strconv.Atoi(raw)
		if err != nil || width <= 0 {
			http.NotFound(w, r)
			return
		}
	}
	body, err := indexes.ItemTrickplayBIF(i.identityContext(r), access, title.Key)
	if !writeTrickplayError(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "index.bif", time.Time{}, bytes.NewReader(body))
}

func writeTrickplayError(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, frontend.ErrNotAvailable) {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Seek preview pending", http.StatusServiceUnavailable)
		return false
	}
	if err != nil {
		http.NotFound(w, r)
		return false
	}
	return true
}

func (i *instance) trickplayItemAccess(w http.ResponseWriter, r *http.Request) (frontend.SessionAccess, frontend.Title, bool) {
	viewer, _, err := i.viewer(r)
	if err != nil || viewer == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return frontend.SessionAccess{}, frontend.Title{}, false
	}
	key, err := ids.ParseRatingKeyGUID(r.PathValue("id"))
	if err != nil || key == 0 {
		http.NotFound(w, r)
		return frontend.SessionAccess{}, frontend.Title{}, false
	}
	title, ok := i.authorizePlaybackItem(r, viewer, key)
	if !ok || mbDeclaredNonVideo(title) {
		http.NotFound(w, r)
		return frontend.SessionAccess{}, frontend.Title{}, false
	}
	title.Key = key
	return frontend.SessionAccess{Viewer: viewer, Device: device(r), Protocol: i.protocol}, title, true
}

func (i *instance) thumbnailSet(w http.ResponseWriter, r *http.Request) {
	access, title, ok := i.trickplayItemAccess(w, r)
	if !ok {
		return
	}
	ctx := i.identityContext(r)
	tiles, supported := i.host.Sessions.(frontend.TrickplayTiles)
	if !supported {
		http.NotFound(w, r)
		return
	}
	offer, available := tiles.TrickplayOffer(ctx, access, title.Key)
	if !available && !offer.Failed {
		if capability, supported := i.host.Sessions.(frontend.SourceTrickplay); supported && capability.SourceTrickplay(ctx, nil, false, nil) {
			offer, available = frontend.DescribeTrickplay(title.Runtime, frontend.TrickplayCoarseInterval, 320)
		}
	}
	if !available || offer.Height <= 0 || offer.Interval <= 0 {
		http.NotFound(w, r)
		return
	}
	type thumbnail struct {
		PositionTicks int64
		ImageTag      string
	}
	var thumbs []thumbnail
	for at := time.Duration(0); at < time.Duration(offer.Count)*offer.Interval; at += frontend.TrickplayCoarseInterval {
		thumbs = append(thumbs, thumbnail{at.Nanoseconds() / 100, fmt.Sprintf("%x-%x-%x", title.Key, at, offer.Revision)})
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonReply(w, map[string]any{"AspectRatio": float64(offer.Width) / float64(offer.Height), "Thumbnails": thumbs})
}

func (i *instance) thumbnailFrame(w http.ResponseWriter, r *http.Request) {
	access, title, ok := i.trickplayItemAccess(w, r)
	if !ok {
		return
	}
	indexes, supported := i.host.Sessions.(frontend.ItemTrickplayBIF)
	ticks := route.Query(r.URL.Query(), "PositionTicks")
	if !supported || len(ticks) != 1 {
		http.NotFound(w, r)
		return
	}
	at, err := strconv.ParseInt(ticks[0], 10, 64)
	if err != nil || at < 0 || at >= frontend.TrickplayMaxDuration.Nanoseconds()/100 {
		http.NotFound(w, r)
		return
	}
	body, err := indexes.ItemTrickplayFrame(i.identityContext(r), access, title.Key, time.Duration(at)*100)
	if !writeTrickplayError(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeContent(w, r, "thumbnail.jpg", time.Time{}, bytes.NewReader(body))
}
