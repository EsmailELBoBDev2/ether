package mediabrowser

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
)

func (i *instance) playlistRoutes() error {
	routes := []struct {
		method, path string
		h            http.HandlerFunc
	}{
		{"GET", "/Playlists/{playlistId}", i.playlist},
		{"GET", "/Playlists/{playlistId}/Items", i.playlistItems},
		{"POST", "/Playlists", i.createPlaylist},
		{"POST", "/Playlists/{playlistId}/Items", i.addPlaylistItems},
		{"DELETE", "/Playlists/{playlistId}/Items", i.removePlaylistItems},
		{"POST", "/Playlists/{playlistId}/Items/{itemId}/Move/{newIndex}", i.movePlaylistItem},
		{"DELETE", "/Playlists/{playlistId}", i.deletePlaylist},
	}
	for _, entry := range routes {
		if err := i.router.Handle(entry.method, entry.path, entry.h); err != nil {
			return err
		}
	}
	return nil
}

func (i *instance) playlistLibrary(r *http.Request) (*frontend.Viewer, frontend.PlaylistLibrary, bool) {
	viewer, _, err := i.viewer(r)
	if err != nil || viewer == nil {
		return nil, nil, false
	}
	if i.host.Experience == nil {
		return viewer, nil, true
	}
	library, _ := i.host.Experience.(frontend.PlaylistLibrary)
	return viewer, library, true
}

func (i *instance) writePlaylists(w http.ResponseWriter, r *http.Request, viewer *frontend.Viewer, q frontend.ItemQuery) {
	if viewer == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	library, ok := i.host.Experience.(frontend.PlaylistLibrary)
	if !ok {
		jsonReply(w, i.queryResult([]any{}, 0, q.Offset))
		return
	}
	page, err := library.Playlists(r.Context(), viewer, frontend.PageQuery{Offset: q.Offset, Limit: q.Limit})
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	items := make([]any, 0, len(page.Items))
	for _, playlist := range page.Items {
		items = append(items, i.playlistDTO(playlist))
	}
	jsonReply(w, i.queryResult(items, page.Total, q.Offset))
}

func (i *instance) playlistDTO(playlist frontend.Playlist) map[string]any {
	id := ids.RatingKeyGUID(playlist.Key)
	mediaType := "Video"
	if playlist.Audio {
		mediaType = "Audio"
	}
	item := map[string]any{
		"Id": id, "Name": playlist.Title, "Type": "Playlist", "IsFolder": true,
		"ChildCount": len(playlist.Items), "MediaType": mediaType, "Overview": "",
		"ServerId": i.info.ID, "SortName": playlist.Title, "CanDelete": !playlist.Smart,
		"CanDownload": false, "ProviderIds": map[string]string{},
	}
	if i.protocol == "jellyfin" {
		i.jellyfinCollectionFolder(item, id)
		item["Type"] = "Playlist"
		item["ChildCount"] = len(playlist.Items)
		item["MediaType"] = mediaType
		item["CanDelete"] = !playlist.Smart
		delete(item, "CollectionType")
	}
	if i.protocol == "emby" {
		i.embyItemDTO(item, frontend.Title{Key: playlist.Key, Title: playlist.Title}, frontend.WatchStatus{})
		item["Type"] = "Playlist"
		item["IsFolder"] = true
		item["ChildCount"] = len(playlist.Items)
		item["MediaType"] = mediaType
	}
	return item
}

func (i *instance) playlist(w http.ResponseWriter, r *http.Request) {
	viewer, library, ok := i.playlistLibrary(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if library == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	key, err := ids.ParseRatingKeyGUID(r.PathValue("playlistId"))
	if err != nil || key.Kind() != frontend.KindPlaylist {
		http.NotFound(w, r)
		return
	}
	detail, err := i.host.Experience.Item(r.Context(), frontend.ItemRequest{Viewer: viewer, Device: device(r), Key: key})
	if err != nil {
		writePlaylistError(w, err)
		return
	}
	if detail.Playlist == nil {
		http.NotFound(w, r)
		return
	}
	jsonReply(w, i.playlistDTO(*detail.Playlist))
}

func (i *instance) playlistItems(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(frontend.WithoutSynchronousArtworkMetadata(r.Context()))
	viewer, library, ok := i.playlistLibrary(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if library == nil || i.host.Experience == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	key, err := ids.ParseRatingKeyGUID(r.PathValue("playlistId"))
	if err != nil || key.Kind() != frontend.KindPlaylist {
		http.NotFound(w, r)
		return
	}
	q := itemQuery(r)
	page, err := i.host.Experience.Children(r.Context(), viewer, device(r), key, q)
	if err != nil {
		writePlaylistError(w, err)
		return
	}
	states := map[frontend.RatingKey]frontend.WatchStatus{}
	if len(page.Items) > 0 {
		keys := make([]frontend.RatingKey, len(page.Items))
		for n, title := range page.Items {
			keys[n] = title.Key
		}
		states, err = i.host.Experience.UserData(r.Context(), viewer, keys)
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	items := make([]any, 0, len(page.Items))
	i.primeTitleLibraries(r, viewer, page.Items)
	for idx, title := range page.Items {
		item := i.itemDTO(r, title, states[title.Key])
		i.setVideoCanDownload(viewer, item, title)
		i.attachTitleLibrary(r, viewer, item, title)
		if idx < len(page.PlaylistOccurrences) {
			item["PlaylistItemId"] = playlistItemID(title.Key, page.PlaylistOccurrences[idx])
		}
		i.stripPlaceholderMedia(item, title)
		items = append(items, item)
	}
	jsonReply(w, i.queryResult(items, page.Total, q.Offset))
}

func (i *instance) createPlaylist(w http.ResponseWriter, r *http.Request) {
	viewer, library, ok := i.playlistLibrary(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if library == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	name, rawIDs, userID, err := playlistCreateFields(r)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if !sameViewer(viewer, userID) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	keys, err := parseTitleIDs(rawIDs)
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	playlist, err := library.CreatePlaylist(r.Context(), viewer, name, keys)
	if err != nil {
		writePlaylistError(w, err)
		return
	}
	jsonReply(w, i.playlistDTO(*playlist))
}

func (i *instance) addPlaylistItems(w http.ResponseWriter, r *http.Request) {
	viewer, library, key, ok := i.playlistKey(w, r)
	if !ok {
		return
	}
	if !sameViewer(viewer, firstQuery(r, "UserId")) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	raw := firstQuery(r, "Ids")
	if raw == "" {
		var body struct {
			Ids idList `json:"Ids"`
		}
		if r.Body != nil && decode(r, &body) != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		raw = strings.Join(body.Ids, ",")
	}
	keys, err := parseTitleIDs(splitCSV(raw))
	if err != nil || len(keys) == 0 {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if err = library.AddPlaylistItems(r.Context(), viewer, key, keys); err != nil {
		writePlaylistError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (i *instance) removePlaylistItems(w http.ResponseWriter, r *http.Request) {
	viewer, _, key, ok := i.playlistKey(w, r)
	if !ok {
		return
	}
	ids := splitCSV(firstQuery(r, "EntryIds"))
	if len(ids) == 0 {
		writePlaylistError(w, frontend.ErrBadPlaylist)
		return
	}
	i.editPlaylistEntries(w, r, viewer, key, func(entries []frontend.PlaylistEntry) (frontend.PlaylistMutation, error) {
		lookup := make(map[playlistOccurrence]int64, len(entries))
		for _, entry := range entries {
			lookup[playlistOccurrence{entry.Title.Key, entry.Occurrence}] = entry.StorageID
		}
		edit := frontend.PlaylistMutation{Operation: "remove"}
		for _, wireID := range ids {
			occurrence, ok := parsePlaylistOccurrence(wireID)
			if id := lookup[occurrence]; !ok || id == 0 {
				return frontend.PlaylistMutation{}, frontend.ErrNotFound
			} else {
				edit.ItemIDs = append(edit.ItemIDs, id)
			}
		}
		return edit, nil
	})
}

func (i *instance) movePlaylistItem(w http.ResponseWriter, r *http.Request) {
	viewer, _, key, ok := i.playlistKey(w, r)
	if !ok {
		return
	}
	to, err := strconv.Atoi(r.PathValue("newIndex"))
	if err != nil || to < 0 {
		writePlaylistError(w, frontend.ErrBadPlaylist)
		return
	}
	occurrence, ok := parsePlaylistOccurrence(r.PathValue("itemId"))
	if !ok {
		writePlaylistError(w, frontend.ErrNotFound)
		return
	}
	i.editPlaylistEntries(w, r, viewer, key, func(entries []frontend.PlaylistEntry) (frontend.PlaylistMutation, error) {
		for from, entry := range entries {
			if entry.Title.Key != occurrence.key || entry.Occurrence != occurrence.index || entry.StorageID == 0 {
				continue
			}
			if to >= len(entries) {
				return frontend.PlaylistMutation{}, frontend.ErrBadPlaylist
			}
			anchor := entries[to].StorageID
			if anchor == 0 {
				return frontend.PlaylistMutation{}, frontend.ErrNotFound
			}
			edit := frontend.PlaylistMutation{Operation: "move", ItemID: entry.StorageID}
			if from > to {
				edit.BeforeID = anchor
			} else {
				edit.AfterID = anchor
			}
			return edit, nil
		}
		return frontend.PlaylistMutation{}, frontend.ErrNotFound
	})
}

func (i *instance) editPlaylistEntries(w http.ResponseWriter, r *http.Request, viewer *frontend.Viewer, key frontend.RatingKey, resolve func([]frontend.PlaylistEntry) (frontend.PlaylistMutation, error)) {
	editor, ok := i.host.Experience.(frontend.PlaylistEntryEditor)
	if !ok {
		writePlaylistError(w, frontend.ErrNotAvailable)
		return
	}
	if err := editor.EditPlaylistEntries(r.Context(), viewer, key, resolve); err != nil {
		writePlaylistError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (i *instance) deletePlaylist(w http.ResponseWriter, r *http.Request) {
	viewer, library, key, ok := i.playlistKey(w, r)
	if !ok {
		return
	}
	if err := library.DeletePlaylist(r.Context(), viewer, key); err != nil {
		writePlaylistError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (i *instance) playlistKey(w http.ResponseWriter, r *http.Request) (*frontend.Viewer, frontend.PlaylistLibrary, frontend.RatingKey, bool) {
	viewer, library, ok := i.playlistLibrary(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return nil, nil, 0, false
	}
	if library == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return nil, nil, 0, false
	}
	key, err := ids.ParseRatingKeyGUID(r.PathValue("playlistId"))
	if err != nil || key.Kind() != frontend.KindPlaylist {
		http.NotFound(w, r)
		return nil, nil, 0, false
	}
	return viewer, library, key, true
}

func writePlaylistError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, frontend.ErrNotFound):
		http.Error(w, "Not Found", http.StatusNotFound)
	case errors.Is(err, frontend.ErrUnauthorized):
		http.Error(w, "Forbidden", http.StatusForbidden)
	case errors.Is(err, frontend.ErrBadPlaylist):
		http.Error(w, "Bad Request", http.StatusBadRequest)
	default:
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
	}
}

type idList []string

func (l *idList) UnmarshalJSON(body []byte) error {
	if len(body) == 0 || string(body) == "null" {
		return nil
	}
	if body[0] == '"' {
		var text string
		if err := json.Unmarshal(body, &text); err != nil {
			return err
		}
		*l = splitCSV(text)
		return nil
	}
	var values []string
	if err := json.Unmarshal(body, &values); err != nil {
		return err
	}
	*l = values
	return nil
}

func playlistCreateFields(r *http.Request) (string, []string, string, error) {
	name := firstQuery(r, "Name")
	ids := splitCSV(firstQuery(r, "Ids"))
	userID := firstQuery(r, "UserId")
	if r.Body != nil && r.ContentLength != 0 {
		var body struct {
			Name   string `json:"Name"`
			Ids    idList `json:"Ids"`
			UserId string `json:"UserId"`
		}
		if err := decode(r, &body); err != nil {
			return "", nil, "", err
		}
		if body.Name != "" {
			name = body.Name
		}
		if len(body.Ids) > 0 {
			ids = body.Ids
		}
		if body.UserId != "" {
			userID = body.UserId
		}
	}
	return name, ids, userID, nil
}

func parseTitleIDs(values []string) ([]frontend.RatingKey, error) {
	out := make([]frontend.RatingKey, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key, err := ids.ParseRatingKeyGUID(value)
		if err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, nil
}

func playlistItemID(key frontend.RatingKey, occurrence int) string {
	id := ids.RatingKeyGUID(key)
	if occurrence > 0 {
		id += "#" + strconv.Itoa(occurrence)
	}
	return id
}

type playlistOccurrence struct {
	key   frontend.RatingKey
	index int
}

func parsePlaylistOccurrence(entry string) (playlistOccurrence, bool) {
	nth := 0
	if cut := strings.LastIndex(entry, "#"); cut > 0 {
		n, err := strconv.Atoi(entry[cut+1:])
		if err != nil || n < 0 {
			return playlistOccurrence{}, false
		}
		nth = n
		entry = entry[:cut]
	}
	key, err := ids.ParseRatingKeyGUID(entry)
	return playlistOccurrence{key, nth}, err == nil
}

func firstQuery(r *http.Request, name string) string {
	values := route.Query(r.URL.Query(), name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func sameViewer(viewer *frontend.Viewer, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || viewer == nil {
		return id == ""
	}
	if id == strconv.FormatInt(viewer.ID, 10) {
		return true
	}
	guid, err := ids.GUID(ids.User, viewer.ID)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.ReplaceAll(id, "-", ""), guid)
}
