package app

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/plugins"
)

// surfaceTitleDetails calls only enabled plugins that explicitly contribute a
// title.detail slot. The plugin owns its guide cache; this host adapter keeps
// the page-open path bounded and never enumerates or edits a media library.
type surfaceTitleDetails struct{ app *App }

var _ frontend.TitleDetailSource = surfaceTitleDetails{}

func (s surfaceTitleDetails) TitleDetails(ctx context.Context, viewer *core.Viewer, title core.Title) []frontend.TitleDetail {
	if s.app == nil || s.app.pluginsRT == nil || s.app.pluginsRT.mgr == nil || viewer == nil ||
		(title.Type != core.TypeMovie && title.Type != core.TypeShow) || (title.IDs.IMDB == "" && title.IDs.TMDB <= 0) {
		return nil
	}
	mgr := s.app.pluginsRT.mgr
	cacheCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	records, err := mgr.List(cacheCtx)
	if err != nil {
		return nil
	}
	query := map[string]string{"type": string(title.Type), "cacheOnly": "true", "title": title.Title}
	if title.Year > 0 {
		query["year"] = strconv.Itoa(title.Year)
	}
	if title.IDs.IMDB != "" {
		query["imdbId"] = title.IDs.IMDB
	}
	if title.IDs.TMDB > 0 {
		query["tmdbId"] = strconv.FormatInt(title.IDs.TMDB, 10)
	}
	out := make([]frontend.TitleDetail, 0, 1)
	for _, record := range records {
		if !record.Enabled || record.Shadow || record.Manifest.Ether == nil || !record.Manifest.HasCapability(plugins.CapUI) {
			continue
		}
		for _, slot := range record.Manifest.Ether.Contributes.Slots {
			if slot.Slot != "title.detail" || slot.Route == "" {
				continue
			}
			refreshQuery := map[string]string{"type": string(title.Type)}
			for k, v := range query {
				if k != "cacheOnly" {
					refreshQuery[k] = v
				}
			}
			pluginID, refreshPath := record.ID, slot.Route
			s.app.background.Start(func(bg context.Context) {
				refreshCtx, done := context.WithTimeout(bg, 8*time.Second)
				defer done()
				_, _ = mgr.Call(refreshCtx, pluginID, plugins.Request{Method: "GET", Path: refreshPath, Query: refreshQuery})
			})
			resp, callErr := mgr.Call(cacheCtx, pluginID, plugins.Request{Method: "GET", Path: refreshPath, Query: query})
			if callErr != nil || resp.Status < 200 || resp.Status >= 300 || len(resp.Body) == 0 {
				continue
			}
			var envelope struct {
				Detail frontend.TitleDetail `json:"detail"`
			}
			if json.Unmarshal(resp.Body, &envelope) != nil || envelope.Detail.Key == "" || envelope.Detail.Title == "" {
				continue
			}
			envelope.Detail.Categories = boundTitleDetailCategories(envelope.Detail.Categories)
			if len(envelope.Detail.Categories) == 0 {
				continue
			}
			out = append(out, envelope.Detail)
			break
		}
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func boundTitleDetailCategories(in []frontend.TitleDetailCategory) []frontend.TitleDetailCategory {
	const maxCategories, maxItems, maxText = 12, 200, 1200
	if len(in) > maxCategories {
		in = in[:maxCategories]
	}
	out := make([]frontend.TitleDetailCategory, 0, len(in))
	remaining := maxItems
	for _, category := range in {
		category.Name = strings.TrimSpace(category.Name)
		if category.Name == "" {
			continue
		}
		if len(category.Items) > remaining {
			category.Items = category.Items[:remaining]
		}
		items := make([]frontend.TitleDetailItem, 0, len(category.Items))
		for _, item := range category.Items {
			item.Text = strings.TrimSpace(item.Text)
			if item.Text == "" {
				continue
			}
			if text := []rune(item.Text); len(text) > maxText {
				item.Text = string(text[:maxText])
			}
			items = append(items, item)
		}
		category.Items = items
		remaining -= len(items)
		out = append(out, category)
		if remaining == 0 {
			break
		}
	}
	return out
}
