package plex

import (
	"net/http"

	"github.com/braedonsaunders/ether/internal/frontend"
	kitimages "github.com/braedonsaunders/ether/internal/frontend/kit/images"
)

// serveWideCardArtwork composites a Wide shelf card (backdrop + clearLogo or
// title typography fallback) using the shared discovery overlay service. A
// false return lets serveItemImage fall back to the ordinary clean backdrop.
func (s *Server) serveWideCardArtwork(w http.ResponseWriter, r *http.Request, key frontend.RatingKey, requestedWidth int) bool {
	if key.Kind() != frontend.KindMovie && key.Kind() != frontend.KindShow {
		return false
	}
	if requestedWidth > 4000 {
		writeHTTPError(w, http.StatusNotFound)
		return true
	}
	art := s.getHost().Artwork
	discovery := s.discovery()
	if art == nil || discovery == nil || discovery.Overlays == nil {
		return false
	}
	width := min(4000, photoCanvasWidth(r, true))
	if width == 0 {
		width = 960
	}
	ctx := r.Context()
	pr := FromContext(ctx)
	req := frontend.ArtworkRequest{
		Viewer: pr.User,
		Item:   key,
		Device: frontend.Device{Language: pr.Language, Product: pr.Product, Platform: pr.Platform},
	}
	images, complete, err := art.List(ctx, req)
	if err != nil || !complete {
		return false
	}
	var backdropData []byte
	for _, img := range images {
		if img.Kind != frontend.ImageBackdrop {
			continue
		}
		data, _, err := art.Read(ctx, req, img, frontend.ArtworkTransform{Width: kitimages.PosterWidthBucket(max(960, width))})
		if err != nil || len(data) == 0 {
			continue
		}
		backdropData = data
		break
	}
	if len(backdropData) == 0 {
		return false
	}
	var logoData []byte
	for _, img := range images {
		if img.Kind != frontend.ImageLogo {
			continue
		}
		data, _, err := art.Read(ctx, req, img, frontend.ArtworkTransform{})
		if err == nil && len(data) > 0 {
			logoData = data
			break
		}
	}
	var titleStr string
	if stored, ok := s.catalog().(frontend.StoredTitleLookup); ok {
		if t, err := stored.StoredTitle(ctx, key); err == nil && t != nil {
			titleStr = t.Title
		}
	}
	if titleStr == "" {
		if t, err := s.artworkTitle(ctx, key); err == nil && t != nil {
			titleStr = t.Title
		}
	}
	data, ct, err := discovery.Overlays.WideCard(ctx, backdropData, logoData, titleStr, width)
	if err != nil || len(data) == 0 {
		return false
	}
	data, ct, err = s.transformPhoto(r, data, ct)
	if err != nil || len(data) == 0 {
		return false
	}
	w.Header().Add("Vary", "X-Plex-Product, X-Plex-Platform, X-Plex-Token")
	writeArtworkBytes(w, r, data, ct, kitimages.Revalidate)
	return true
}
