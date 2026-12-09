package personalize

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

// libraryCandidates adds local, in-library candidates to the warm model's
// pools. It uses local catalogue pages and stored source pools. All rows
// still pass the same final membership and viewer-policy gates.
func (e *Engine) libraryCandidates(ctx context.Context, user *core.User, section core.MediaType, hc core.HubContext, model *userModel) (*userModel, uint64) {
	if section == "" || hc.SectionID <= 0 || hc.HomeScoped || e.opts.BrowsePageLibrary == nil || e.opts.LibraryMembers == nil {
		return model, 0
	}
	id := core.LibraryID(hc.SectionID)
	_, _, scoped, err := e.opts.LibraryMembers(ctx, id, nil)
	if err != nil || !scoped {
		return model, 0
	}
	rows, _ := reqmemo.Do(ctx, fmt.Sprintf("personalize:library-candidates:%p:%d:%d:%s:%d:%d:%t", e, user.ID, id, section, model.version, hc.Now.Unix()/60, model.generic), func() ([]*candRow, error) {
		b := &builder{
			e: e, ctx: core.WithSearchLocalOnly(core.WithLocalResponse(ctx)), user: *user, now: hc.Now,
			generic: model.generic, taste: model.taste, library: id, media: section,
			memo: map[string][]core.Title{}, statuses: map[core.RatingKey]core.WatchStatus{},
			fits: map[core.RatingKey]fitMemo{},
		}
		var rows []*candRow
		for _, gen := range generators {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !libraryCatalogueGenerator(gen.kind, section) {
				continue
			}
			rows = append(rows, e.runGenerator(gen, b)...)
		}
		return rows, nil
	})
	if len(rows) == 0 {
		return model, 0
	}

	// Include the live pool in the assembly memo. Keep the model's revision
	// intact so delivered cards can retain their positions in a visit.
	h := fnv.New64a()
	supplements := make(map[string]*candRow, len(rows))
	for _, row := range rows {
		supplements[row.id] = row
		fmt.Fprint(h, row.id, "\x00")
		for _, items := range [][]candItem{row.items, row.typed[section], row.relaxed, row.relaxedTyped[section]} {
			for _, item := range items {
				fmt.Fprintf(h, "%d:%g:%g;", item.t.Key, item.base, item.fit)
			}
			fmt.Fprint(h, "\x00")
		}
	}
	out := *model
	out.rows = slices.Clone(model.rows)
	for i, original := range out.rows {
		if local := supplements[original.id]; local != nil {
			out.rows[i] = mergeLibraryRow(original, local, section)
			delete(supplements, original.id)
		}
	}
	for _, row := range rows {
		if supplements[row.id] != nil {
			out.rows = append(out.rows, row)
		}
	}
	return &out, h.Sum64()
}

// Only generators whose catalogue inputs can be supplied locally run here.
// Keep this explicit so adding an upstream or AI generator cannot put it on
// the client request path.
func libraryCatalogueGenerator(kind string, section core.MediaType) bool {
	switch kind {
	case KindTop10Today, KindTop10, KindPopular, KindTopRated, KindNewReleases, KindHiddenGems,
		KindNewThisWeek, KindPerson, KindShowcase, KindTrending, KindTrendingTaste, KindBecause:
		return true
	case KindEra, KindWorld, KindOccasion, KindAcclaimed, KindTopGenre, KindStudio:
		return section == core.TypeMovie
	case KindStartNew, KindBinge, KindLimited, KindAiringTaste, KindNetwork:
		return section == core.TypeShow
	default:
		return false
	}
}

func mergeLibraryRow(original, local *candRow, section core.MediaType) *candRow {
	items := func(row *candRow, relaxed bool) []candItem {
		pool, typed := row.items, row.typed
		if relaxed && row.relaxed != nil {
			pool, typed = row.relaxed, row.relaxedTyped
		}
		if own, ok := typed[section]; ok {
			return own
		}
		return pool
	}
	merge := func(relaxed bool) []candItem {
		warm, scoped := items(original, relaxed), items(local, relaxed)
		// Ordered charts keep their warm order. Other rows are ranked again
		// by the normal assembly and can prefer the score from the scoped pool.
		first, second := scoped, warm
		if original.keepOrder {
			first, second = warm, scoped
		}
		out := make([]candItem, 0, len(first)+len(second))
		seen := make(map[core.RatingKey]bool, cap(out))
		for _, pool := range [][]candItem{first, second} {
			for _, item := range pool {
				if !seen[item.t.Key] {
					out = append(out, item)
					seen[item.t.Key] = true
				}
			}
		}
		return out
	}
	row := *original
	row.items, row.typed = merge(false), nil
	if original.relaxed != nil || local.relaxed != nil {
		row.relaxed, row.relaxedTyped = merge(true), nil
	}
	return &row
}
