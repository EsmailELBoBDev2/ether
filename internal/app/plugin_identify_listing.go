package app

import (
	"context"
	"path"
	"time"

	"github.com/braedonsaunders/ether/internal/localmedia"
	"github.com/braedonsaunders/ether/internal/localmedia/identify"
	"github.com/braedonsaunders/ether/internal/localmedia/scan"
	"github.com/braedonsaunders/ether/internal/plugins"
)

func (a *App) identifyPluginListing(ctx context.Context, arrFolder string, files []plugins.ListedMediaFile) (any, error) {
	ctx = beginLocalSearchScope(ctx)
	listing := make([]identify.Entry, 0, len(files))
	arrListing := make([]localmedia.Entry, 0, len(files))
	for _, file := range files {
		kind := scan.ListedFileKind(path.Base(file.Path))
		if kind != scan.Video && kind != scan.Subtitle {
			continue
		}
		var modified time.Time
		if file.Modified != 0 {
			modified = time.Unix(file.Modified, 0)
		}
		listing = append(listing, identify.Entry{RelPath: file.Path, Size: file.Size, Kind: identify.Kind(kind), ModTime: modified})
		arrListing = append(arrListing, localmedia.Entry{RelPath: file.Path, Size: file.Size, Kind: localmedia.Kind(kind), ModTime: modified})
	}
	search := newLocalTMDBSearch(a.tmdb)
	options := identify.Options{Searcher: search, EpisodeChecker: search.EpisodeExists}
	if arrFolder != "" {
		var err error
		options.Arr, err = a.localArrForPreview(ctx, localmedia.Root{Path: arrFolder}, arrListing)
		if err != nil {
			return nil, err
		}
	}
	return identify.Identify(ctx, listing, options)
}
