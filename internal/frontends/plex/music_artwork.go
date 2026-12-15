package plex

import (
	"net/http"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	kitimages "github.com/braedonsaunders/ether/internal/frontend/kit/images"
)

const (
	maxAlbumTrackCoverScan     = 25
	maxAlbumTrackCoverAttempts = 5
)

func (s *Server) musicParentThumb(keyPath string, parent frontend.TitleParent) string {
	title := frontend.Title{Key: parent.Key, UpdatedAt: parent.UpdatedAt}
	stamp := s.ownerArtworkVersion(&title, frontend.ImagePoster)
	if stamp == "" {
		stamp = imageStamp(&title)
	}
	if parent.Role == frontend.MediaRoleArtist {
		stamp = s.posterStamp(stamp)
	}
	return keyPath + "/thumb/" + stamp
}

func musicAlbumArtistKey(title *frontend.Title) frontend.RatingKey {
	if title == nil {
		return 0
	}
	for _, parent := range title.MediaParents {
		if parent.Role == frontend.MediaRoleArtist && parent.Key != 0 {
			return parent.Key
		}
	}
	return title.ShowKey
}

func (s *Server) serveMusicCover(w http.ResponseWriter, r *http.Request, title *frontend.Title, element string, width int) {
	ctx := frontend.WithoutArtworkMetadata(frontend.WithNoContainerExpand(r.Context()))
	r = r.WithContext(ctx)
	pr := FromContext(ctx)
	if photoQueryValue(r.URL.Query(), "minSize") == "1" {
		_, height := photoDimensions(r)
		width = max(width, height)
	}
	width = min(width, 4000)
	write := func(data []byte, ct string, err error) bool {
		if err != nil || len(data) == 0 || ctx.Err() != nil {
			return false
		}
		data, ct, err = s.transformPhoto(r, data, ct)
		if err != nil || len(data) == 0 {
			return false
		}
		w.Header().Add("Vary", "X-Plex-Product")
		w.Header().Add("Vary", "X-Plex-Token")
		writeArtworkBytes(w, r, data, ct, kitimages.Revalidate)
		return true
	}
	if s.tryMusicCover(r, title, element, width, write) {
		return
	}
	// Resolve fallback artwork on demand under the same outer viewer:
	//   - track: own -> album (own -> release/release-group -> sibling track) -> artist
	//   - album: own -> release/release-group -> child track -> artist
	if track, ok := title.MusicTrack(); ok || s.plexTypeFor(ctx, title) == plexBaseTrack {
		albumKey, artistKey := title.ParentKey, title.ShowKey
		if ok {
			albumKey, artistKey = track.Album.Key, track.Artist.Key
		}
		if albumKey != 0 && albumKey != title.Key && ctx.Err() == nil {
			if album, err := s.kindItem(ctx, pr, albumKey); err == nil && s.canSeePluginTitle(ctx, pr.User, album) {
				if s.tryMusicCover(r, album, "thumb", width, write) ||
					s.tryMusicAlbumTrackCover(r, album, title.Key, width, write) {
					return
				}
			}
		}
		if artistKey != 0 && artistKey != title.Key && artistKey != albumKey && ctx.Err() == nil {
			if artist, err := s.kindItem(ctx, pr, artistKey); err == nil && s.canSeePluginTitle(ctx, pr.User, artist) &&
				s.tryMusicCover(r, artist, "thumb", width, write) {
				return
			}
		}
	} else if s.plexTypeFor(ctx, title) == plexBaseAlbum {
		if s.tryMusicAlbumTrackCover(r, title, 0, width, write) {
			return
		}
		if artistKey := musicAlbumArtistKey(title); artistKey != 0 && artistKey != title.Key && ctx.Err() == nil {
			if artist, err := s.kindItem(ctx, pr, artistKey); err == nil && s.canSeePluginTitle(ctx, pr.User, artist) &&
				s.tryMusicCover(r, artist, "thumb", width, write) {
				return
			}
		}
	}
	// Keep a temporary failure retryable. No image bytes have been written.
	w.Header().Set("Cache-Control", "private, no-store")
	writeHTTPError(w, http.StatusNotFound)
}

func (s *Server) tryMusicAlbumTrackCover(r *http.Request, album *frontend.Title, skipTrack frontend.RatingKey, width int, write func([]byte, string, error) bool) bool {
	ctx := r.Context()
	if album == nil || album.Key == 0 || s.exp() == nil || ctx.Err() != nil {
		return false
	}
	pr := FromContext(ctx)
	page, err := s.exp().Children(ctx, pr.User, plexDevice(pr), album.Key, frontend.ItemQuery{Limit: maxAlbumTrackCoverScan})
	if err != nil || len(page.Items) == 0 {
		return false
	}
	seen := make(map[string]bool, maxAlbumTrackCoverAttempts)
	attempts := 0
	for i := range page.Items {
		if ctx.Err() != nil || attempts >= maxAlbumTrackCoverAttempts {
			break
		}
		child := &page.Items[i]
		if child.Key == 0 || child.Key == album.Key || child.Key == skipTrack || child.SelfChild {
			continue
		}
		if !s.canSeePluginTitle(ctx, pr.User, child) {
			continue
		}
		dedup := pluginTitleElementPath(child, "thumb")
		if dedup == "" {
			dedup = child.BackdropPath
		}
		if dedup == "" {
			if caa := child.CoverArtArchiveURLs(); len(caa) > 0 {
				dedup = caa[0]
			}
		}
		if dedup == "" || seen[dedup] {
			continue
		}
		seen[dedup] = true
		attempts++
		if s.tryMusicCover(r, child, "thumb", width, write) {
			return true
		}
	}
	return false
}

func (s *Server) tryMusicCover(r *http.Request, title *frontend.Title, element string, width int, write func([]byte, string, error) bool) bool {
	ctx := r.Context()
	pr := FromContext(ctx)
	art := s.getHost().Artwork
	req := frontend.ArtworkRequest{Viewer: pr.User, Device: plexDevice(pr), Item: title.Key, PluginNetwork: true}
	listedCount := 0
	if art != nil {
		if images, _, err := art.List(ctx, req); err == nil {
			listedCount = len(images)
			kinds := []string{frontend.ImagePoster, frontend.ImageThumb, frontend.ImageStill, frontend.ImageBackdrop}
			if element == "thumb" && title.Type == frontend.TypeEpisode {
				kinds[0], kinds[1] = kinds[1], kinds[0]
			}
			if title.PosterPath == "" && title.StillPath == "" && title.ThumbPath == "" && title.BackdropPath != "" {
				kinds = []string{frontend.ImageBackdrop, frontend.ImageThumb, frontend.ImageStill, frontend.ImagePoster}
			}
			for _, kind := range kinds {
				for _, img := range images {
					if img.Kind == kind && img.Path != "" && ctx.Err() == nil &&
						write(art.Read(ctx, req, img, frontend.ArtworkTransform{Width: width})) {
						return true
					}
				}
			}
		}
	}
	// Relative provider paths can have a usable original when the configured
	// size is missing or broken. Hosts without an Artwork service keep their
	// guarded fetcher for the item's own projected external URL.
	path := pluginTitleElementPath(title, element)
	kind := frontend.ImagePoster
	if path == "" && title.BackdropPath != "" {
		path = title.BackdropPath
		kind = frontend.ImageBackdrop
	}
	tryRemote := func(rawURL, imgKind string) bool {
		if ctx.Err() != nil || rawURL == "" {
			return false
		}
		if strings.HasPrefix(rawURL, "https://") || strings.HasPrefix(rawURL, "http://") {
			if art != nil {
				return write(art.Read(ctx, req, frontend.Image{Kind: imgKind, Path: rawURL}, frontend.ArtworkTransform{Width: width}))
			}
			return s.channelLogos != nil && write(s.channelLogos.GetUntrustedURL(ctx, rawURL))
		}
		for _, size := range []string{tmdbSize(width), "original"} {
			if img, err := s.svc().images.Get(ctx, s.svc().imageURL(rawURL, size), s.now()); err == nil && img != nil && write(img.Data, img.ContentType, nil) {
				return true
			}
			if size == "original" || ctx.Err() != nil {
				break
			}
		}
		return false
	}
	if tryRemote(path, kind) {
		return true
	}
	if art == nil || listedCount == 0 {
		for _, caaURL := range title.CoverArtArchiveURLs() {
			if caaURL == path {
				continue
			}
			if tryRemote(caaURL, frontend.ImagePoster) {
				return true
			}
		}
	}
	return false
}
