package admin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type scopedCatalogDescriber interface {
	DescribeScopedSearch(context.Context, *core.User, string, bool, string, string) (core.DescriptiveResult, error)
}

func (h *Handler) writeCatalogDescription(w http.ResponseWriter, r *http.Request, filter core.Filter, browser CatalogBrowser) {
	access, _ := RequestAccess(r.Context())
	source, ok := h.deps.CatalogHelper.(scopedCatalogDescriber)
	result := core.DescriptiveResult{State: "unavailable"}
	query := strings.TrimSpace(filter.Query)
	if access.Owner && ok && query != "" && len(query) <= 1000 {
		var scope string
		if filter.LibraryScopeID != 0 {
			scope = fmt.Sprintf("library:%d", filter.LibraryScopeID)
		}
		var err error
		result, err = source.DescribeScopedSearch(r.Context(), &core.User{ID: access.OwnerID, IsOwner: true}, query, false, string(filter.Type), scope)
		if err != nil {
			result.State = "failed"
		}
	}
	if browser != nil && len(result.Items) > 0 {
		// Reapply current console filters and visibility to the cached AI
		// candidates. Keep model ordering and never count the whole catalogue.
		keys := make([]core.RatingKey, 0, len(result.Items))
		for _, title := range result.Items {
			if filter.IncludeKeys == nil || slices.Contains(filter.IncludeKeys, title.Key) {
				keys = append(keys, title.Key)
			}
		}
		filter.Query = ""
		filter.IncludeKeys = keys
		if len(keys) == 0 {
			result.Items = nil
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			page, err := browser.BrowseTitles(ctx, core.BrowseQuery{
				Filter: filter, Limit: len(keys), Sort: core.SortKey, NoTotal: true,
			})
			if err != nil {
				h.writeServiceError(w, err)
				return
			}
			visible := make(map[core.RatingKey]core.Title, len(page.Items))
			for _, title := range page.Items {
				visible[title.Key] = title
			}
			items := make([]core.Title, 0, len(visible))
			for _, title := range result.Items {
				if current, ok := visible[title.Key]; ok {
					items = append(items, current)
				}
			}
			result.Items = items
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"state": result.State, "retryAfterSeconds": result.RetryAfterSeconds,
		"budgetMs": core.DescriptiveSearchBudget.Milliseconds(),
		"spec":     result.Spec, "items": cardsFor(result.Items),
	})
}
