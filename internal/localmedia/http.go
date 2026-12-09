package localmedia

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// LibraryCreator creates Local folders libraries (internal/libraries).
type LibraryCreator interface {
	CreateLocalFolders(ctx context.Context, name string) (core.Library, error)
}

// HandlerDeps wires the owner API. Identifier and Scanner are wave 2's to
// supply; both may be nil (preview/rescan then explain themselves).
type HandlerDeps struct {
	Service    *Service
	Libraries  LibraryCreator
	Identifier Identifier
	Scanner    Scanner
}

// Handler is the owner console API for Local folders. The app mounts it as
// an admin extension, behind the owner API's LAN, token and CSRF checks.
//
// Routes (relative to the extension mount):
//
//	POST /libraries            {name}                      create a Local folders library
//	POST /roots                {libraryId, path}           add a root
//	GET  /roots?libraryId=                                 list roots
//	POST /roots/{id}/edit      {path}                      change the folder
//	POST /roots/{id}/remove?confirm=1                      remove Ether's rows only
//	POST /roots/{id}/rescan                                ask the scanner to run the root
//	POST /preview              {path}                      what's in this folder?
//	GET  /health?libraryId=                                per-root health
//	GET  /needs-look?libraryId=&limit=                     the queue
//	POST /needs-look/{fileId}  {kind, candidate, season, episodes, edition}
//	POST /files/{fileId}/unmatch                           undo a match
//	GET  /personal?libraryId=&limit=&offset=               personal items
//	GET  /folders?path=                                    server folder browser
func Handler(deps HandlerDeps) http.Handler {
	h := &handler{deps: deps}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /libraries", h.createLibrary)
	mux.HandleFunc("POST /roots", h.createRoot)
	mux.HandleFunc("GET /roots", h.listRoots)
	mux.HandleFunc("POST /roots/{id}/edit", h.editRoot)
	mux.HandleFunc("POST /roots/{id}/remove", h.removeRoot)
	mux.HandleFunc("POST /roots/{id}/rescan", h.rescanRoot)
	mux.HandleFunc("POST /preview", h.preview)
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("GET /needs-look", h.needsLook)
	mux.HandleFunc("POST /needs-look/{fileId}", h.resolveNeedsLook)
	mux.HandleFunc("POST /files/{fileId}/unmatch", h.unmatch)
	mux.HandleFunc("GET /personal", h.personal)
	mux.HandleFunc("GET /folders", h.folders)
	return mux
}

type handler struct{ deps HandlerDeps }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	msg := "Something went wrong"
	switch {
	case errors.Is(err, ErrNotFound):
		status, msg = http.StatusNotFound, "Not found"
	case errors.Is(err, ErrInvalid):
		status, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrConfirmNeeded):
		status, msg = http.StatusBadRequest, "Removing a folder needs confirmation"
	case errors.Is(err, ErrRootOffline):
		status, msg = http.StatusConflict, "That folder is offline"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return false
	}
	return true
}

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func queryLibrary(r *http.Request) core.LibraryID {
	id, _ := strconv.ParseInt(r.URL.Query().Get("libraryId"), 10, 64)
	return core.LibraryID(id)
}

func queryInt(r *http.Request, name string) int {
	n, _ := strconv.Atoi(r.URL.Query().Get(name))
	return n
}

func (h *handler) createLibrary(w http.ResponseWriter, r *http.Request) {
	if h.deps.Libraries == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Libraries are not available"})
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	lib, err := h.deps.Libraries.CreateLocalFolders(r.Context(), body.Name)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"library": lib})
}

func (h *handler) createRoot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LibraryID core.LibraryID `json:"libraryId"`
		Path      string         `json:"path"`
	}
	if !decode(w, r, &body) {
		return
	}
	root, err := h.deps.Service.CreateRoot(r.Context(), body.LibraryID, body.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A root scans as soon as it is added, outside the request.
	h.registerAndKick(r, root)
	writeJSON(w, http.StatusOK, map[string]any{"root": root})
}

// scanKicker is the background-scan entry point a wired Scanner may
// offer; without it the handler falls back to a detached ScanRoot.
type scanKicker interface{ Kick(rootID string) }

func (h *handler) kickScan(r *http.Request, id int64) {
	if h.deps.Scanner == nil {
		return
	}
	rootID := strconv.FormatInt(id, 10)
	if k, ok := h.deps.Scanner.(scanKicker); ok {
		k.Kick(rootID)
		return
	}
	go func() { _, _ = h.deps.Scanner.ScanRoot(context.WithoutCancel(r.Context()), rootID) }()
}

func (h *handler) registerAndKick(r *http.Request, root Root) {
	if h.deps.Scanner == nil {
		return
	}
	h.deps.Scanner.AddRoot(RootRef{ID: strconv.FormatInt(root.ID, 10), Path: root.Path})
	h.kickScan(r, root.ID)
}

func (h *handler) listRoots(w http.ResponseWriter, r *http.Request) {
	roots, err := h.deps.Service.ListRoots(r.Context(), queryLibrary(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if roots == nil {
		roots = []Root{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"roots": roots})
}

func (h *handler) editRoot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := h.deps.Service.UpdateRootPath(r.Context(), id, body.Path); err != nil {
		writeErr(w, err)
		return
	}
	root, err := h.deps.Service.GetRoot(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A moved root scans its new folder straight away.
	h.registerAndKick(r, root)
	writeJSON(w, http.StatusOK, map[string]any{"root": root})
}

func (h *handler) removeRoot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	confirm := r.URL.Query().Get("confirm") == "1"
	if err := h.deps.Service.RemoveRoot(r.Context(), id, confirm); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": true})
}

func (h *handler) rescanRoot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	if h.deps.Scanner == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Scanning is not available yet"})
		return
	}
	if _, err := h.deps.Service.GetRoot(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	// The scan runs in the background; the health list shows progress.
	h.kickScan(r, id)
	writeJSON(w, http.StatusOK, map[string]any{"scanning": true})
}

func (h *handler) preview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Pick a folder first"})
		return
	}
	counts, err := Preview(r.Context(), h.deps.Identifier, body.Path, PreviewSampleCap)
	if err != nil {
		if h.deps.Identifier == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Matching is not available yet"})
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"preview": counts})
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	rows, err := h.deps.Service.Health(r.Context(), queryLibrary(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"health": rows})
}

func (h *handler) needsLook(w http.ResponseWriter, r *http.Request) {
	items, err := h.deps.Service.NeedsLook(r.Context(), queryLibrary(r), queryInt(r, "limit"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []NeedsLookItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *handler) resolveNeedsLook(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "fileId")
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var body struct {
		Kind      string     `json:"kind"`
		Candidate *Candidate `json:"candidate"`
		Season    int        `json:"season"`
		Episodes  []int      `json:"episodes"`
		Edition   string     `json:"edition"`
	}
	if !decode(w, r, &body) {
		return
	}
	err := h.deps.Service.ResolveNeedsLook(r.Context(), id, ManualMatch{
		Candidate: body.Candidate, Kind: body.Kind, Season: body.Season,
		Episodes: body.Episodes, Edition: body.Edition,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"resolved": true})
}

func (h *handler) unmatch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "fileId")
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	if err := h.deps.Service.Unmatch(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unmatched": true})
}

func (h *handler) personal(w http.ResponseWriter, r *http.Request) {
	items, err := h.deps.Service.ListPersonal(r.Context(), queryLibrary(r), queryInt(r, "limit"), queryInt(r, "offset"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []PersonalItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type folderEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// folders is the server folder browser: directories only, one level. It
// sits behind the owner API, so the owner browses their own server.
func (h *handler) folders(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if strings.TrimSpace(p) == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			p = home
		} else {
			p = string(filepath.Separator)
		}
	}
	p = filepath.Clean(p)
	entries, err := os.ReadDir(p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ether cannot read that folder"})
		return
	}
	folders := []folderEntry{}
	for _, e := range entries {
		if len(folders) >= 500 {
			break
		}
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			folders = append(folders, folderEntry{Name: e.Name(), Path: filepath.Join(p, e.Name())})
		}
	}
	parent := filepath.Dir(p)
	if parent == p {
		parent = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": p, "parent": parent, "folders": folders})
}
