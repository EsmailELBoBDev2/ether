package mediabrowser

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/ids"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
)

type musicParentSet struct {
	albums bool
	keys   []frontend.RatingKey
	people []string
}

func parseMusicParents(r *http.Request) []musicParentSet {
	var sets []musicParentSet
	for _, field := range []string{"AlbumIds", "ArtistIds", "AlbumArtistIds", "ContributingArtistIds"} {
		values := route.Query(r.URL.Query(), field)
		if len(values) == 0 {
			continue
		}
		set := musicParentSet{albums: field == "AlbumIds"}
		for _, value := range values {
			for _, id := range splitCSV(value) {
				key, err := ids.ParseRatingKeyGUID(id)
				if err == nil && key != 0 {
					set.keys = append(set.keys, key)
				} else if !set.albums {
					set.people = append(set.people, strings.ReplaceAll(strings.ToLower(id), "-", ""))
				}
			}
		}
		slices.Sort(set.keys)
		slices.Sort(set.people)
		set.keys = slices.Compact(set.keys)
		set.people = slices.Compact(set.people)
		sets = append(sets, set)
	}
	return sets
}

func (i *instance) musicParentPage(r *http.Request, v *frontend.Viewer, q frontend.ItemQuery, sets []musicParentSet, parent string) (frontend.Page, error) {
	ctx := r.Context()
	view := facetView(r)
	for _, set := range sets {
		if len(set.keys)+len(set.people) == 0 {
			return frontend.Page{}, nil
		}
	}
	// A lone facet person can use the ordinary indexed library page directly.
	if len(sets) == 1 && len(sets[0].keys) == 0 && len(sets[0].people) == 1 && q.Filter.Person == 0 && view != "invalid" {
		person, err := i.musicPersonID(r, v, view, sets[0].people[0])
		if err != nil {
			return frontend.Page{}, nil
		}
		q.Filter.Person = person
		q.SuppressExpand = true
		count := q.Limit == 0
		if count {
			q.Offset, q.Limit = 0, 1
		}
		page, err := i.host.Experience.LibraryItems(ctx, v, device(r), view, q)
		if count {
			page.Items = nil
		}
		return page, err
	}
	sub := q
	sub.Offset, sub.Limit, sub.AdjacentTo, sub.StartAt = 0, 0, 0, 0
	sub.SuppressExpand = true
	var result map[frontend.RatingKey]frontend.Title
	intersect := func(matches map[frontend.RatingKey]frontend.Title) {
		if result == nil {
			result = matches
			return
		}
		for key := range result {
			if _, ok := matches[key]; !ok {
				delete(result, key)
			}
		}
	}
	children := func(key frontend.RatingKey, query frontend.ItemQuery) ([]frontend.Title, error) {
		page, err := i.host.Experience.Children(ctx, v, device(r), key, query)
		if errors.Is(err, frontend.ErrNotFound) {
			return nil, nil
		}
		return page.Items, err
	}
	for _, set := range sets {
		matches := make(map[frontend.RatingKey]frontend.Title)
		childQuery := sub
		childQuery.Recursive = q.Recursive || !set.albums
		for _, key := range set.keys {
			if !i.libraryAllowsParent(r, v, key) {
				continue
			}
			items, err := children(key, childQuery)
			if err != nil {
				return frontend.Page{}, err
			}
			for _, item := range items {
				if !set.albums || item.ParentKey == key || slices.ContainsFunc(item.MediaParents, func(p frontend.TitleParent) bool {
					return p.Key == key && p.Role == frontend.MediaRoleAlbum
				}) {
					matches[item.Key] = item
				}
			}
		}
		for _, id := range set.people {
			person, err := i.musicPersonID(r, v, view, id)
			if err != nil || q.Filter.Person != 0 && q.Filter.Person != person {
				continue
			}
			personQuery := sub
			personQuery.Filter.Person = person
			for offset := 0; ; {
				personQuery.Offset, personQuery.Limit = offset, 200
				page, err := i.host.Experience.LibraryItems(ctx, v, device(r), view, personQuery)
				if errors.Is(err, frontend.ErrNotFound) {
					break
				}
				if err != nil {
					return frontend.Page{}, err
				}
				for _, item := range page.Items {
					matches[item.Key] = item
				}
				offset += len(page.Items)
				if len(page.Items) == 0 || offset >= page.Total {
					break
				}
			}
		}
		intersect(matches)
		if len(result) == 0 {
			return frontend.Page{}, nil
		}
	}
	if key, err := ids.ParseRatingKeyGUID(parent); err == nil && key != 0 {
		items, err := children(key, sub)
		if err != nil {
			return frontend.Page{}, err
		}
		matches := make(map[frontend.RatingKey]frontend.Title, len(items))
		for _, item := range items {
			matches[item.Key] = item
		}
		intersect(matches)
	}
	if values := route.Query(r.URL.Query(), "Ids"); len(values) > 0 {
		matches := make(map[frontend.RatingKey]frontend.Title)
		for _, value := range values {
			for _, id := range splitCSV(value) {
				if key, err := ids.ParseRatingKeyGUID(id); err == nil {
					matches[key] = frontend.Title{}
				}
			}
		}
		intersect(matches)
	}
	items := make([]frontend.Title, 0, len(result))
	for _, title := range result {
		items = append(items, title)
	}
	if q.Sort == "" {
		q.Sort = frontend.SortTitle
		if sets[0].albums {
			q.Sort = frontend.SortIndex
		}
	}
	frontend.SortBrowseTitles(items, q)
	total := len(items)
	if q.AdjacentTo != 0 {
		anchor := slices.IndexFunc(items, func(t frontend.Title) bool { return t.Key == q.AdjacentTo })
		if anchor < 0 {
			return frontend.Page{}, frontend.ErrNotFound
		}
		return frontend.Page{Items: items[max(anchor-1, 0):min(anchor+2, total)], Total: total, TotalExact: true}, nil
	}
	start := min(max(q.Offset, 0), total)
	end := start + min(max(q.Limit, 0), total-start)
	return frontend.Page{Items: items[start:end], Total: total, TotalExact: true}, nil
}

func (i *instance) musicPersonID(r *http.Request, v *frontend.Viewer, view, id string) (int64, error) {
	facet, err := i.resolveFacetFilter(r, v, view, "person", id)
	if err != nil {
		return 0, err
	}
	person, err := strconv.ParseInt(facet.Key, 10, 64)
	if person <= 0 && err == nil {
		err = strconv.ErrSyntax
	}
	return person, err
}
