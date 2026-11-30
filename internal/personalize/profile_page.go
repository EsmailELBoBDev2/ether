package personalize

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

// ViewerRowPage resolves the same page used by the frontend row pipeline.
func (e *Engine) ViewerRowPage(ctx context.Context, library string) core.RowPage {
	section := "home"
	if library != "" {
		section = "library:" + library
	}
	p, _ := e.Page(ctx, e.pageKeyFor(ctx, section))
	return p
}

// ViewerHomeLayoutStamp identifies the saved Home layout across restarts.
func (e *Engine) ViewerHomeLayoutStamp() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if page, ok := e.pages[core.PageHome]; ok {
		return strconv.FormatInt(page.Revision, 10) + ":" + page.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// ViewerRowBindings maps served hub IDs to the configured row they use or to
// the automatic shelf's shared identity.
func (e *Engine) ViewerRowBindings(ctx context.Context, page core.RowPage, viewer int64, rows []frontend.Row) map[string]core.RowOverride {
	plan := e.compilePlan(ctx, page, page.Revision != 0, viewer)
	out := make(map[string]core.RowOverride, len(rows))
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		if rule := plan.matchBase(core.HomeRow{HubID: row.ID, Kind: row.Kind}); rule != nil && rule.RowID != "" {
			out[row.ID] = core.RowOverride{Row: rule.RowID}
		} else {
			out[row.ID] = core.RowOverride{Hub: core.RowPlacementHub(row.ID)}
		}
	}
	return out
}

// SaveViewerRowPage uses the same revision check and invalidation as the
// Recommendations console.
func (e *Engine) SaveViewerRowPage(ctx context.Context, page core.RowPage) error {
	_, err := e.SavePage(ctx, page)
	if err == ErrPageConflict {
		return frontend.ErrRowPageConflict
	}
	return err
}

// ViewerRowTitle supplies safe labels for automatic rows that are hidden and
// consequently absent from the authorized frontend row snapshot.
func (e *Engine) ViewerRowTitle(id string) (kind, title string) {
	kind, _ = sourceOf(id, strings.TrimPrefix(id, "home."))
	source, ok := e.sourceInfo(kind)
	if ok {
		return kind, source.Title
	}
	return "", "Section"
}
