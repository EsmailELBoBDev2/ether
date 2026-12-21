package app

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/artwork"
	artworkservice "github.com/braedonsaunders/ether/internal/artwork/service"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/plugins"
	"github.com/braedonsaunders/ether/internal/plugins/frontendadapter"
)

func (a *App) adapterArtURL(issuer *frontendadapter.TicketIssuer) func(context.Context, string, int64, string, plugins.ArtURLOptions) (string, error) {
	return func(ctx context.Context, pluginID string, viewerID int64, itemRef string, opts plugins.ArtURLOptions) (string, error) {
		key, ok := plugins.AdapterKeyFromContext(ctx)
		if !ok || issuer == nil || a.pluginsRT == nil || a.pluginsRT.adapterCtrl == nil {
			return "", plugins.ErrPermissionDenied
		}
		mount := a.pluginsRT.adapterCtrl.MountPath(frontendadapter.AdapterID(pluginID, key))
		grant, err := a.adapterArtwork(ctx, pluginID, key, mount, viewerID, itemRef, opts.Role)
		if err != nil {
			return "", err
		}
		token, err := issuer.IssueArtwork(grant)
		if err != nil {
			return "", plugins.ErrUnavailable
		}
		path := (&url.URL{Path: mount + frontendadapter.AdapterArtworkPath + token}).EscapedPath()
		if opts.Absolute {
			if origin := a.adapterStreamOrigin(ctx, pluginID); origin != "" {
				path = strings.TrimRight(origin, "/") + path
			}
		}
		return path, nil
	}
}

// adapterArtwork uses the same library grants, Rules and content policy as
// viewer-scoped adapter reads. The only locator comes from the stored item.
func (a *App) adapterArtwork(ctx context.Context, pluginID, key, mount string, viewerID int64, itemRef, role string) (frontendadapter.ArtworkGrant, error) {
	noArt := frontendadapter.ArtworkGrant{}
	if mount == "" || a.pluginsRT == nil || a.pluginsRT.mgr == nil || a.cfg == nil ||
		!a.cfg.Read().Frontends[string(frontendadapter.AdapterID(pluginID, key))].Enabled {
		return noArt, core.ErrNotFound
	}
	ref, err := core.ParseItemRef(itemRef)
	if err != nil || ref.Plugin() != pluginID {
		return noArt, core.ErrNotFound
	}
	rec, err := a.pluginsRT.mgr.Get(ctx, pluginID)
	if err != nil || !rec.Enabled || !rec.Manifest.HasCapability(plugins.CapFrontendAdapter) {
		return noArt, core.ErrNotFound
	}
	index := slices.IndexFunc(enabledAdapterMetas(rec), func(meta plugins.FrontendAdapterMeta) bool {
		return meta.Key == key && meta.PathPrefix == mount && slices.Contains(meta.Libraries, ref.Kind())
	})
	if index < 0 {
		return noArt, core.ErrNotFound
	}
	ctx = plugins.WithCallContext(ctx, "/ether/v1/frontend/"+key+"/", "")
	viewer, lib, allowed, err := a.adapterKindLibrary(ctx, pluginID, viewerID, ref.Kind())
	if err != nil || !allowed {
		return noArt, core.ErrNotFound
	}
	ctx = core.WithCatalogViewer(ctx, viewer)
	ids, err := a.adapterKindVisibleIDs(ctx, pluginID, ref.Kind(), viewer, lib, []string{ref.External()})
	if err != nil || len(ids) != 1 {
		return noArt, core.ErrNotFound
	}
	item, id, err := a.pluginsRT.pluginitems.GetByRef(ctx, ref)
	if err != nil || id != lib.ID {
		return noArt, core.ErrNotFound
	}
	for _, art := range item.Art {
		if strings.TrimSpace(art.Source()) != "" && (role == "" || role == art.Role) {
			return frontendadapter.ArtworkGrant{
				ViewerID: viewerID, LibraryID: id, PluginID: pluginID, AdapterKey: key,
				Mount: mount, ItemRef: ref, Artwork: art,
			}, nil
		}
	}
	return noArt, core.ErrNotFound
}

func (m adapterManager) ServeAdapterArtwork(w http.ResponseWriter, r *http.Request, pluginID, key, mount string, allow func(int64) bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	frontendadapter.SetSandboxHeaders(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	a := m.app
	token, ok := strings.CutPrefix(r.URL.Path, mount+frontendadapter.AdapterArtworkPath)
	if !ok || r.URL.RawQuery != "" || a.pluginsRT == nil || a.pluginsRT.adapterTickets == nil {
		http.NotFound(w, r)
		return
	}
	grant, err := a.pluginsRT.adapterTickets.RedeemArtwork(token, pluginID, key, mount)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if allow != nil && !allow(grant.ViewerID) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}
	current, err := a.adapterArtwork(r.Context(), pluginID, key, mount, grant.ViewerID, grant.ItemRef.String(), grant.Artwork.Role)
	if err != nil || current != grant {
		http.NotFound(w, r)
		return
	}
	data, _, err := a.readPluginArtworkURL(r.Context(), current.LibraryID, current.Artwork.ProjectedPath())
	if err != nil || len(data) == 0 || len(data) > artworkservice.MaxImageBytes {
		http.NotFound(w, r)
		return
	}
	ct, err := artwork.PluginRasterType(data)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}
