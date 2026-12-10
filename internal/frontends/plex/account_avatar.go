package plex

import (
	"crypto/hmac"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/go-chi/chi/v5"
)

const accountAvatarPrefix = "/accounts/avatars/"

var accountAvatarPath = regexp.MustCompile(`^` + accountAvatarPrefix + `([0-9]+)/([A-Za-z0-9_-]+)$`)

// Plex Web loads account thumbnails in the browser. Publish a URL on the
// connected server's origin so the artwork works as a standalone image and
// any Plex/Gravatar redirects and credentials stay on the server.
func (s *Server) accountAvatarURL(r *http.Request, viewer *frontend.Viewer) string {
	if !strings.EqualFold(FromContext(r.Context()).Product, "Plex Web") || s.getHost().Artwork == nil {
		return viewer.Thumb
	}
	img, ok := frontend.ViewerAvatarImage(viewer)
	scheme, host := s.requestOrigin(r)
	if !ok || host == "" {
		return viewer.Thumb
	}
	u := url.URL{Scheme: scheme, Host: host, Path: accountAvatarPrefix + strconv.FormatInt(viewer.ID, 10) + "/" + s.accountAvatarSignature(img)}
	return u.String()
}

func (s *Server) accountAvatarSignature(img frontend.Image) string {
	return s.artworkSignature("ether-account-avatar-v1", img.Subject+"\x00"+img.Tag)
}

func (s *Server) handleAccountAvatar(w http.ResponseWriter, r *http.Request) {
	s.serveAccountAvatar(w, r, chi.URLParam(r, "viewer"), chi.URLParam(r, "signature"))
}

func (s *Server) serveAccountAvatar(w http.ResponseWriter, r *http.Request, id, signature string) {
	host := s.getHost()
	viewerID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || viewerID <= 0 || len(signature) != 24 || host.Identity == nil || host.Artwork == nil {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	viewer, err := host.Identity.ActiveUser(r.Context(), viewerID)
	img, ok := frontend.ViewerAvatarImage(viewer)
	if err != nil || !ok || !hmac.Equal([]byte(signature), []byte(s.accountAvatarSignature(img))) {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	data, contentType, err := host.Artwork.Read(r.Context(), frontend.ArtworkRequest{Viewer: viewer}, img, frontend.ArtworkTransform{})
	if err != nil || len(data) == 0 {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	data, contentType, err = s.transformPhoto(r, data, contentType)
	if err != nil {
		writeHTTPError(w, http.StatusNotFound)
		return
	}
	writeArtworkBytes(w, r, data, contentType, "private, max-age=300")
}
