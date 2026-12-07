package personalize

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

const KindPickedByEther = "picked-by-ether"
const FeaturedBannerMigration = "home-slots-featured-banner"

func migratePageSlots(ctx context.Context, tx *sql.Tx) error {
	return migratePageDocuments(ctx, tx, func(ctx context.Context, tx *sql.Tx, page *core.RowPage, _ string) (bool, error) {
		if page.ListOrder {
			return false, nil
		}
		if page.Key == core.PageHome {
			for _, row := range page.Rows {
				if row.Source.Kind != KindFeaturedBanner {
					continue
				}
				place := row.Placement
				hidden := place.Mode == core.PlacementHide ||
					place.Audience.Mode == core.AudienceOnly && len(place.Audience.Viewers) == 0
				for _, variant := range page.Variants {
					for _, override := range variant.Rows {
						if override.Row == row.ID && override.Placement != nil && override.Placement.Mode != core.PlacementHide && override.Placement.Audience.Includes(variant.Viewer) {
							hidden = false
						}
					}
				}
				if hidden {
					if _, err := tx.ExecContext(ctx, `INSERT INTO personalize_meta(k, v) VALUES(?, 'off') ON CONFLICT(k) DO NOTHING`, FeaturedBannerMigration); err != nil {
						return false, err
					}
				}
				break
			}
		}
		convertPageSlots(page)
		return true, nil
	})
}

func convertPageSlots(page *core.RowPage) {
	page.ListOrder = true
	banners := map[string]bool{}
	var fixed, other []core.Row
	customized := map[string]bool{}
	for _, v := range page.Variants {
		for _, o := range v.Rows {
			if o.Look != nil || o.Placement != nil && o.Placement.Mode == core.PlacementPinned {
				customized[o.Row] = true
			}
		}
	}
	for _, row := range page.Rows {
		if row.Source.Kind == KindFeaturedBanner {
			banners[row.ID] = true
			continue
		}
		if row.Placement.Mode == core.PlacementPinned {
			fixed = append(fixed, row)
			continue
		}
		if row.Placement.Mode == core.PlacementAuto && !customized[row.ID] && isUneditedSuggestion(page.Key, row) {
			row.Source = core.RowSource{Kind: KindPickedByEther}
			row.Name = ""
		}
		other = append(other, row)
	}
	page.Rows = placePinned(other, fixed, func(row core.Row) int { return max(0, row.Placement.Position-1) })
	for i := range page.Variants {
		variant := &page.Variants[i]
		variant.Rows = slices.DeleteFunc(variant.Rows, func(o core.RowOverride) bool { return banners[o.Row] })
		onlyFixed := fixedOnly(page.OnlyFixed)
		if variant.OnlyFixed != nil {
			onlyFixed = *variant.OnlyFixed
		}
		overrides := make(map[string]bool, len(variant.Rows))
		for j := range variant.Rows {
			override := &variant.Rows[j]
			if override.Placement == nil {
				continue
			}
			overrides[override.Row] = true
			place := *override.Placement
			if row := page.RowByID(override.Row); row != nil {
				place = listVisibility(row.Source.Kind, place, onlyFixed)
			} else {
				clearPosition(&place)
			}
			override.Placement = &place
		}
		if onlyFixed == fixedOnly(page.OnlyFixed) {
			continue
		}
		for _, row := range page.Rows {
			if overrides[row.ID] || row.Source.Kind == KindPickedByEther || row.Placement.Mode != core.PlacementAuto {
				continue
			}
			place := listVisibility(row.Source.Kind, row.Placement, onlyFixed)
			variant.Rows = append(variant.Rows, core.RowOverride{Row: row.ID, Placement: &place})
		}
	}
	for i := range page.Rows {
		row := &page.Rows[i]
		row.Placement = listVisibility(row.Source.Kind, row.Placement, fixedOnly(page.OnlyFixed))
	}
}

func fixedOnly(value *bool) bool {
	return value != nil && *value
}

func listVisibility(kind string, place core.RowPlacement, onlyFixed bool) core.RowPlacement {
	if onlyFixed && place.Mode == core.PlacementAuto && kind != KindPickedByEther {
		place.Mode = core.PlacementHide
	}
	clearPosition(&place)
	return place
}

func clearPosition(place *core.RowPlacement) {
	if place.Mode == core.PlacementPinned {
		place.Mode = core.PlacementAuto
	}
	place.Position, place.NotAbove, place.NotBelow, place.Priority = 0, 0, 0, 0
}

func isUneditedSuggestion(key core.PageKey, row core.Row) bool {
	if row.ID != starterRowID(key, row.Source.Kind) || row.Look != (core.RowLook{}) ||
		len(row.Scope.Libraries) > 0 || row.Scope.PerLibrary ||
		row.Source.CollectionID != "" {
		return false
	}
	switch row.Source.Kind {
	case KindContinue, KindUpNext, KindWatchlist, KindLive:
		return false
	}
	for _, template := range [][]templateRow{homeTemplate, moviesTemplate, showsTemplate} {
		for _, candidate := range template {
			if candidate.kind == row.Source.Kind && candidate.name == row.Name && maps.Equal(candidate.params, row.Source.Params) {
				return true
			}
		}
	}
	return false
}

func listRowIdentity(row core.HomeRow) string {
	if row.ProjectionID != "" {
		return row.ProjectionID
	}
	return row.HubID
}

func arrangeListRows(rows []core.HomeRow, pl *pagePlan, user int64, hc core.HubContext, limit int, unwatched map[string]int) []core.HomeRow {
	byRow := map[string][]core.HomeRow{}
	counts := map[string]int{}
	var suggestions [][]core.HomeRow
	suggestionGroups := map[string]int{}
	countedProducers := map[string]bool{}
	var hidden, out []core.HomeRow
	seen := map[string]bool{}
	for _, row := range rows {
		id := listRowIdentity(row)
		if seen[id] {
			continue
		}
		seen[id] = true
		p := pl.match(row)
		if p == nil {
			if !row.Hidden && row.EmptyReason == "" && row.DuplicateOf == "" && rowHasItems(row) && pl.canFillSuggestion(row, user, hc) {
				if row.ProjectionID == "" {
					suggestions = append(suggestions, []core.HomeRow{row})
				} else {
					stem := hubStem(row.HubID)
					index, ok := suggestionGroups[stem]
					if !ok {
						index = len(suggestions)
						suggestionGroups[stem] = index
						suggestions = append(suggestions, nil)
					}
					suggestions[index] = append(suggestions[index], row)
				}
			}
			continue
		}
		row = resetPlacement(row)
		applyRule(&row, p)
		if code, reason := p.hiddenReason(user, hc); code != "" {
			row.Hidden, row.HiddenCode, row.HiddenReason = true, code, reason
		}
		count, checked := unwatched[id]
		if row.Hidden || p.Look.HideWatched && checked && count == 0 || row.EmptyReason != "" || row.DuplicateOf != "" || !rowHasItems(row) {
			row.Hidden = true
			hidden = append(hidden, row)
			continue
		}
		producer := p.Row + "/" + hubStem(row.HubID)
		sameProducer := row.ProjectionID != "" && countedProducers[producer]
		if sameProducer || p.MaxPerPage <= 0 || counts[p.Row] < p.MaxPerPage {
			if !sameProducer {
				counts[p.Row]++
				countedProducers[producer] = true
			}
			byRow[p.RowID] = append(byRow[p.RowID], row)
		}
	}
	slots := 0
	for _, p := range pl.rules {
		chosen := byRow[p.RowID]
		if p.Source == KindPickedByEther && p.active(user, hc) && !pl.onlyFixed() && len(suggestions) > 0 {
			for i, group := range suggestions {
				for _, row := range group {
					if count, checked := unwatched[listRowIdentity(row)]; p.Look.HideWatched && checked && count == 0 {
						continue
					}
					applyRule(&row, p)
					chosen = append(chosen, row)
				}
				if len(chosen) > 0 {
					suggestions = slices.Delete(suggestions, i, i+1)
					break
				}
			}
		}
		projectionSlot := 0
		for _, row := range chosen {
			if row.ProjectionID != "" && projectionSlot > 0 {
				row.Slot = projectionSlot
				out = append(out, row)
			} else if slots < limit {
				slots++
				row.Slot = slots
				if row.ProjectionID != "" {
					projectionSlot = slots
				}
				out = append(out, row)
			} else {
				row.Hidden, row.HiddenCode, row.HiddenReason = true, "page_full", "May not show: the page is full"
				hidden = append(hidden, row)
			}
		}
	}
	return append(out, hidden...)
}

// canFillSuggestion also protects the original hub ID used for loading more.
func (pl *pagePlan) canFillSuggestion(row core.HomeRow, user int64, hc core.HubContext) bool {
	if !pl.page.ListOrder || pl.onlyFixed() || !suggestionKind(row.Kind) {
		return false
	}
	src, _ := sourceOf(row.HubID, row.Kind)
	if place, ok := pl.byHub[core.RowPlacementHub(row.HubID)]; ok && place.Mode == core.PlacementHide && place.Audience.Includes(user) {
		return false
	}
	hasSlot := false
	for _, p := range pl.rules {
		if p.Gate == "audience" {
			continue
		}
		if p.Source == src {
			return false
		}
		hasSlot = hasSlot || p.Source == KindPickedByEther && p.active(user, hc)
	}
	return hasSlot
}

func suggestionKind(kind string) bool {
	switch kind {
	case KindContinue, KindUpNext, KindWatchlist, KindFavorites, KindLive:
		return false
	}
	_, ok := kindByName[kind]
	return ok
}
