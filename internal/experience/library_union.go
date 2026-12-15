package experience

import (
	"context"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/reqmemo"
)

func recursiveRootTitleQuery(q frontend.ItemQuery) bool {
	return q.MediaBrowserTypes && q.Recursive && q.Filter.Query == "" && q.CollectionKey == 0 &&
		q.Level == "" && q.Role == "" && len(q.UnservedTypes) == 0 &&
		len(q.Types) > 0 && indexedBrowseQuery(&Library{}, q)
}

// rootTitlePage handles explicit recursive Movie/Series requests. Their
// catalogue results share one key space, even across local, Arr and TMDB
// libraries. Keep the regular library readers for trees and plugin results.
func (s *Service) rootTitlePage(ctx context.Context, v *core.User, q frontend.ItemQuery) (core.Page, bool, error) {
	if !recursiveRootTitleQuery(q) || s.d.BrowseTitleUnion == nil || s.d.PageExclusions == nil {
		return core.Page{}, false, nil
	}
	libs := []core.Library{}
	if s.d.PluginLibraries == nil {
		for _, lib := range s.libraries() {
			libs = append(libs, core.Library{ID: core.LibraryID(lib.ID), Source: core.LibraryBuiltin, MediaType: lib.Type})
		}
	} else {
		var err error
		libs, err = reqmemo.Do(ctx, "experience:pluginlibs", func() ([]core.Library, error) {
			return s.d.PluginLibraries.Libraries(ctx)
		})
		if err != nil {
			return core.Page{}, true, err
		}
	}

	var filters []core.Filter
	exclusions := make(map[core.MediaType]LibraryPageExclusions, len(q.Types))
	availableInSQL := true
	for _, lib := range libs {
		if !v.AllowsLibrary(lib.ID) {
			continue
		}
		mt, _, ok := s.publishedLibrary(ctx, lib)
		if !ok {
			continue
		}
		if lib.IsPluginBacked() {
			if (q.IndexedOnly && (q.CatalogueOnly || q.Filter.Group != nil)) || wantsCataloguePerson(q.Filter) {
				continue
			}
			// A plugin can declare Movie/Series even when its root uses a
			// different type. Probe its actual listing before using the union.
			probe := q
			probe.Offset, probe.Limit, probe.NoTotal = 0, 1, true
			page, err := s.pluginLibraryItems(ctx, v, lib, s.sanitizePluginLibraryQuery(ctx, lib, probe))
			if err != nil || len(page.Items) > 0 || page.Expanding {
				return core.Page{}, false, err
			}
			continue
		}
		if lib.Source == core.LibraryCollection && lib.CollectionID <= 0 {
			continue
		}
		for _, typ := range []core.MediaType{core.TypeMovie, core.TypeShow} {
			if (mt != "" && mt != typ) || !slices.Contains(q.Types, typ) || slices.Contains(q.ExcludedTypes, typ) {
				continue
			}
			ex, ok := exclusions[typ]
			if !ok {
				ex = s.d.PageExclusions(ctx, v, typ)
				if ex.Err != nil {
					return core.Page{}, true, ex.Err
				}
				exclusions[typ] = ex
			}
			f := s.libraryBrowseFilter(ctx, v, lib, q.Filter)
			f.Type = typ
			f, fits, none := viewerBrowseFilter(f, v, ex, typ)
			if !fits {
				return core.Page{}, false, nil
			}
			if none {
				continue
			}
			f, fits, none, err := s.userStateFilter(ctx, v, f, q)
			if err != nil || !fits {
				return core.Page{}, false, err
			}
			if !none {
				filters = append(filters, f)
				availableInSQL = availableInSQL && ex.AvailabilityInSQL
			}
		}
	}
	bq := core.BrowseQuery{Sort: q.Sort, Desc: q.Desc, Offset: max(q.Offset, 0), Limit: q.Limit}
	if q.Sort.IsLastViewed() {
		bq.SortLastViewed, bq.SortViewerID = true, v.ID
	}
	page, err := s.d.BrowseTitleUnion(ctx, bq, filters)
	if err != nil {
		return core.Page{}, true, err
	}
	if s.indexedPageHolds(ctx, v, page.Items, q, availableInSQL) {
		return page, true, nil
	}
	// An owned title can pass a library's policy even when discovery hides
	// it globally. Validate it in a scope that actually admitted its key.
	if s.d.MatchTitleKeys == nil {
		return core.Page{}, false, nil
	}
	pending := slices.Clone(page.Items)
	for _, f := range filters {
		if len(pending) == 0 {
			break
		}
		keys := make([]core.RatingKey, 0, len(pending))
		for _, title := range pending {
			if f.IncludeKeys == nil || slices.Contains(f.IncludeKeys, title.Key) {
				keys = append(keys, title.Key)
			}
		}
		if len(keys) == 0 {
			continue
		}
		f.IncludeKeys = keys
		matched, err := s.d.MatchTitleKeys(ctx, f)
		if err != nil {
			return core.Page{}, true, err
		}
		scoped := core.WithLibraryVisibilityScope(ctx, f)
		items := make([]core.Title, 0, len(matched))
		for _, title := range pending {
			if matched[title.Key] {
				items = append(items, title)
			}
		}
		if s.indexedPageHolds(scoped, v, items, q, exclusions[f.Type].AvailabilityInSQL) {
			pending = slices.DeleteFunc(pending, func(title core.Title) bool { return matched[title.Key] })
		}
	}
	return page, len(pending) == 0, nil
}
