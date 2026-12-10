package mediabrowser

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/frontend/kit/mediasafety"
)

const (
	videoHLSSegments = "/Videos/{id}/hls1/{resource...}"
	videoHLSLegacy   = "/Videos/{id}/sessions/media/{path...}"
	videoHLSJoined   = "/Videos/{id}//sessions/media/{path...}"
	videoHLSSession  = "PlaySessionId"
	videoHLSGrant    = "MediaGrant"
	videoHLSResource = "MediaResource"
)

func splitVideoMedia(value string) (session, grant, resource string, ok bool) {
	session, rest, _ := strings.Cut(value, "/")
	grant, resource, _ = strings.Cut(rest, "/")
	ok = hlsRenditionName.MatchString(session) && hlsRenditionName.MatchString(grant) && validVideoHLSResource(resource)
	return
}

func validVideoHLSResource(resource string) bool {
	if strings.HasPrefix(resource, "/") || path.Clean(resource) != resource {
		return false
	}
	dirs, name := path.Split(resource)
	for dir := range strings.SplitSeq(strings.TrimSuffix(dirs, "/"), "/") {
		if dir != "" && !hlsRenditionName.MatchString(dir) {
			return false
		}
	}
	// Live TV resources include encryption keys and init maps with no extension.
	return hlsResourceName.MatchString(name) || dirs == "live/resource/" && hlsRenditionName.MatchString(name)
}

func videoHLSItem(item frontend.RatingKey, channel string) string {
	if channel != "" {
		id, _ := ids.StringGUID(ids.Channel, channel)
		return id
	}
	return ids.RatingKeyGUID(item)
}

// Keep playlists at the item directory so both playlist-relative clients
// and clients that join every reference onto /Videos/{id}/ resolve them.
func videoHLSReference(session, grant, resource, name string, query url.Values) string {
	query.Set(videoHLSSession, session)
	query.Set(videoHLSGrant, grant)
	query.Del(videoHLSResource)
	if strings.HasSuffix(resource, ".m3u8") {
		query.Set(videoHLSResource, resource)
	} else {
		name = "hls1/" + resource
	}
	return (&url.URL{Path: name, RawQuery: query.Encode()}).String()
}

func videoHLSURL(item, mediaPath string) string {
	value, ok := strings.CutPrefix(mediaPath, "/sessions/media/")
	if !ok || item == "" {
		return mediaPath
	}
	session, grant, resource, ok := splitVideoMedia(value)
	if !ok || !strings.HasSuffix(resource, ".m3u8") {
		return mediaPath
	}
	return "/Videos/" + item + "/" + videoHLSReference(session, grant, resource, "master.m3u8", url.Values{})
}

func (i *instance) serveVideoHLS(w http.ResponseWriter, r *http.Request) {
	mediasafety.SetHeaders(w)
	if i.host.Sessions == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	query := r.URL.Query()
	var session, grant, resource string
	var ok bool
	legacy := r.PathValue("path")
	if legacy != "" {
		session, grant, resource, ok = splitVideoMedia(legacy)
	} else {
		session, grant = query.Get(videoHLSSession), query.Get(videoHLSGrant)
		resource = r.PathValue("resource")
		if resource == "" {
			resource = query.Get(videoHLSResource)
			if !strings.HasSuffix(resource, ".m3u8") {
				http.NotFound(w, r)
				return
			}
		}
		ok = hlsRenditionName.MatchString(session) && hlsRenditionName.MatchString(grant) && validVideoHLSResource(resource)
		for _, key := range []string{videoHLSSession, videoHLSGrant, videoHLSResource} {
			query.Del(key)
		}
	}
	if !ok || r.PathValue("id") == "" {
		http.NotFound(w, r)
		return
	}
	// Carry the item and verified peer through the broker's media delivery hop.
	query.Set(frontend.MediaBrowserHLSItemParam, r.PathValue("id"))
	peer, _ := frontend.ClientIP(i.identityContext(r))
	query.Set(frontend.MediaBrowserHLSPeerParam, peer.Unmap().String())
	forward := r.Clone(r.Context())
	forward.URL.Path = "/sessions/media/" + session + "/" + grant + "/" + resource
	forward.URL.RawPath = ""
	forward.URL.RawQuery = query.Encode()
	if legacy != "" {
		i.serveSessionMedia(w, forward)
		return
	}
	i.serveHLSPlaylist(w, forward, func(body string) string {
		base := url.URL{Path: forward.URL.Path}
		scope := "/sessions/media/" + session + "/" + grant + "/"
		return rewritePlaylistURIs(body, func(raw string) string {
			target := localPlaylistTarget(raw, &base, scope)
			if target == nil {
				return raw
			}
			resource := strings.TrimPrefix(target.Path, scope)
			if !validVideoHLSResource(resource) {
				return raw
			}
			return videoHLSReference(session, grant, resource, "main.m3u8", target.Query())
		})
	})
}
