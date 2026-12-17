package experience

import (
	"context"
	"maps"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
)

func (s *Service) localMovieLibraries(ctx context.Context, v *core.User) ([]core.Library, error) {
	if s.d.LocalMovieTitles == nil {
		return nil, nil
	}
	libs, err := s.readFilterLibraries(ctx, v)
	if err != nil {
		return nil, err
	}
	var local []core.Library
	for _, lib := range libs {
		sources := lib.BrowseSources()
		if lib.FolderOnly() && len(sources) == 1 && core.IsLocalCatalogueSource(sources[0]) &&
			searchScopeType(filterMediaType(lib), core.TypeMovie) && !lib.RulesBroken {
			local = append(local, lib)
		}
	}
	return local, nil
}

// localMovieTitles authorizes only the supplied keys against published local
// libraries. A catalogue row by itself does not prove local file membership.
func (s *Service) localMovieTitles(ctx context.Context, v *core.User, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	if s.d.LocalMovieTitles == nil {
		return nil, nil
	}
	var movies []core.RatingKey
	for _, key := range keys {
		if key.Kind() == core.KindMovie {
			movies = append(movies, key)
		}
	}
	if len(movies) == 0 {
		return nil, nil
	}
	libs, err := s.localMovieLibraries(ctx, v)
	if err != nil {
		return nil, err
	}
	out := make(map[core.RatingKey]core.Title)
	for _, lib := range libs {
		titles, err := s.readLocalMovies(ctx, v, lib, movies)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, titles)
	}
	return out, nil
}

func (s *Service) readLocalMovies(ctx context.Context, v *core.User, lib core.Library, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	ctx = core.WithCatalogViewer(ctx, v)
	filter := s.libraryBrowseFilter(ctx, v, lib, core.Filter{Type: core.TypeMovie, MaxContentRating: v.MaxContentRating})
	filter.Type = core.TypeMovie
	out := make(map[core.RatingKey]core.Title)
	for batch := range slices.Chunk(keys, 200) {
		titles, err := s.d.LocalMovieTitles(ctx, v, filter, batch)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, titles)
	}
	if s.d.StepAside != nil && len(out) > 0 {
		titles := slices.Collect(maps.Values(out))
		clear(out)
		for _, title := range s.d.StepAside.FilterAvailable(ctx, titles) {
			out[title.Key] = title
		}
	}
	return out, nil
}

func (s *Service) localMovieTitle(ctx context.Context, v *core.User, key core.RatingKey) (*core.Title, error) {
	rows, err := s.localMovieTitles(ctx, v, []core.RatingKey{key})
	if title, ok := rows[key]; ok {
		return &title, nil
	}
	return nil, err
}
