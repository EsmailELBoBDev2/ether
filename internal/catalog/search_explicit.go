package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

const explicitTMDBSearchWait = 1500 * time.Millisecond

type explicitTMDBRequestKey struct{}

func boundedExplicitTMDB(ctx context.Context) bool {
	return core.ExplicitSearch(ctx) && !core.ColdSearch(ctx) &&
		(!core.SearchLocalOnly(ctx) || core.WantsSearchOffers(ctx))
}

func (c *Catalog) cachedExplicitTMDBSearch(ctx context.Context, key string, wait time.Duration, fetch func(context.Context) ([]core.Title, error)) ([]core.Title, bool) {
	if hits, ok := c.remoteSearches.get(key, c.now()); ok {
		return hits, false
	}
	// Candidate-window retries share the first attempt's budget. A
	// completed lookup is still readable from the cache above.
	if memo := core.SearchMemoFrom(ctx); memo != nil {
		attempt := new(bool)
		if memo.LoadOrStore(key, attempt) != attempt {
			return nil, true
		}
	}
	if c.refreshMissed(key) {
		return nil, false
	}
	work := WithReadWaitBudget(core.WithoutLocalResponse(ctx), wait)
	got, err := c.hydrateValue(work, key, wait, func(ctx context.Context) (any, error) {
		if hits, ok := c.remoteSearches.get(key, c.now()); ok {
			return hits, nil
		}
		ctx, cancel := context.WithTimeout(ctx, explicitTMDBSearchWait)
		defer cancel()
		hits, err := fetch(context.WithValue(ctx, explicitTMDBRequestKey{}, true))
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
		c.rememberListSummaries(hits)
		c.remoteSearches.put(key, hits, c.now())
		return hits, nil
	})
	if err != nil {
		if errors.Is(err, errHydrating) && c.refreshing(key) {
			core.SearchPendingFrom(ctx).Mark()
		}
		return nil, true
	}
	hits, _ := got.([]core.Title)
	return hits, true
}

func (c *Catalog) fetchTitleSearch(ctx context.Context, query string, wantMovie, wantTV bool, limit, maxPages int) ([]core.Title, error) {
	var hits []core.Title
	switch {
	case wantMovie && wantTV:
		for page := 1; page <= maxPages && len(hits) < limit*2; page++ {
			res, err := c.tmdb().SearchMulti(ctx, query, page)
			if err != nil {
				if page == 1 {
					return nil, err
				}
				break
			}
			for _, result := range res.Results {
				switch result.MediaType {
				case "movie":
					hits = append(hits, c.movieToTitle(ctx, result.AsMovie()))
				case "tv":
					hits = append(hits, c.tvToTitle(ctx, result.AsTV()))
				}
			}
			if page >= res.TotalPages {
				break
			}
		}
	case wantMovie:
		res, err := c.tmdb().SearchMovies(ctx, query, 1)
		if err != nil {
			return nil, err
		}
		for _, movie := range res.Results {
			hits = append(hits, c.movieToTitle(ctx, movie))
		}
	case wantTV:
		res, err := c.tmdb().SearchTV(ctx, query, 1)
		if err != nil {
			return nil, err
		}
		for _, show := range res.Results {
			hits = append(hits, c.tvToTitle(ctx, show))
		}
	}
	return hits, nil
}

type searchTitleID struct {
	imdb string
	tmdb int64
	tvdb int64
	typ  core.MediaType
	// anime names an anime database (animemap.AniList, MAL, AniDB, Kitsu)
	// and animeID its id; search maps them to the title first.
	anime   string
	animeID int64
}

func (id searchTitleID) valid() bool {
	return id.imdb != "" || id.tmdb != 0 || id.tvdb != 0 || id.animeID != 0
}

// animeSearchPrefixes are the typed forms of anime database ids ("mal:5114").
var animeSearchPrefixes = map[string]string{
	"anilist:": "anilist", "mal:": "mal", "myanimelist:": "mal", "anidb:": "anidb", "kitsu:": "kitsu",
}

// animeSearchHosts are the anime database sites whose /anime/<id> pages
// search accepts.
var animeSearchHosts = map[string]string{
	"anilist.co": "anilist", "myanimelist.net": "mal", "anidb.net": "anidb", "kitsu.app": "kitsu", "kitsu.io": "kitsu",
}

func parseSearchTitleID(query string) searchTitleID {
	q := strings.ToLower(query)
	imdb := func(text string) searchTitleID {
		if validProviderIMDbID(text) {
			return searchTitleID{imdb: text}
		}
		return searchTitleID{}
	}
	tmdb := func(text string, typ core.MediaType) searchTitleID {
		if n, ok := parseProviderInt(text); ok && n < core.AllocatedTitleBase {
			return searchTitleID{tmdb: n, typ: typ}
		}
		return searchTitleID{}
	}
	if id := imdb(q); id.valid() {
		return id
	}
	positive := func(text string) (int64, bool) {
		n, ok := parseProviderInt(text)
		return n, ok && n > 0 && n < core.AllocatedTitleBase
	}
	tvdb := func(text string) searchTitleID {
		if n, ok := positive(text); ok {
			return searchTitleID{tvdb: n, typ: core.TypeShow}
		}
		return searchTitleID{}
	}
	anime := func(db, text string) searchTitleID {
		if n, ok := positive(text); ok {
			return searchTitleID{anime: db, animeID: n}
		}
		return searchTitleID{}
	}
	if text, ok := strings.CutPrefix(q, "tvdb:"); ok {
		return tvdb(text)
	}
	for prefix, db := range animeSearchPrefixes {
		if text, ok := strings.CutPrefix(q, prefix); ok {
			return anime(db, text)
		}
	}
	if text, ok := strings.CutPrefix(q, "tmdb:"); ok {
		if n, ok := strings.CutPrefix(text, "tv:"); ok {
			return tmdb(n, core.TypeShow)
		}
		if n, ok := strings.CutPrefix(text, "movie:"); ok {
			return tmdb(n, core.TypeMovie)
		}
		return tmdb(text, "")
	}
	if !strings.Contains(q, "://") {
		q = "https://" + q
	}
	u, err := url.Parse(q)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return searchTitleID{}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	host := strings.TrimPrefix(u.Hostname(), "www.")
	// TheTVDB pages name a series by slug; only the id forms are usable
	// without a TVDB lookup: /dereferrer/series/<id> and ?tab=series&id=<id>.
	if host == "thetvdb.com" {
		if len(parts) >= 3 && parts[0] == "dereferrer" && parts[1] == "series" {
			return tvdb(parts[2])
		}
		if values := u.Query(); values.Get("tab") == "series" {
			return tvdb(values.Get("id"))
		}
		return searchTitleID{}
	}
	if db, ok := animeSearchHosts[host]; ok {
		// AniDB also has short links (anidb.net/a5114).
		if db == "anidb" && len(parts) == 1 && strings.HasPrefix(parts[0], "a") {
			return anime(db, parts[0][1:])
		}
		if len(parts) >= 2 && parts[0] == "anime" {
			return anime(db, parts[1])
		}
		return searchTitleID{}
	}
	if len(parts) < 2 {
		return searchTitleID{}
	}
	switch {
	case (host == "imdb.com" || host == "m.imdb.com") && parts[0] == "title":
		return imdb(parts[1])
	case host == "themoviedb.org":
		text, _, _ := strings.Cut(parts[1], "-")
		switch parts[0] {
		case "movie":
			return tmdb(text, core.TypeMovie)
		case "tv":
			return tmdb(text, core.TypeShow)
		}
	}
	return searchTitleID{}
}

func (c *Catalog) searchByTitleID(ctx context.Context, id searchTitleID, wantMovie, wantTV bool) ([]core.Title, error) {
	if id.animeID != 0 {
		lookup := c.animeTitleIDs.Load()
		if lookup == nil {
			return nil, nil
		}
		ids, typ, ok := (*lookup)(id.anime, id.animeID)
		if !ok {
			return nil, nil
		}
		id = searchTitleID{imdb: ids.IMDB, tmdb: ids.TMDB, tvdb: ids.TVDB, typ: typ}
		if !id.valid() {
			return nil, nil
		}
	}
	movie := wantMovie && id.typ != core.TypeShow
	tv := wantTV && id.typ != core.TypeMovie
	if !movie && !tv {
		return nil, nil
	}
	var hits []core.Title
	var err error
	var localTypes []string
	if movie {
		localTypes = append(localTypes, "'movie'")
	}
	if tv {
		localTypes = append(localTypes, "'show'")
	}
	where := " FROM catalog_titles WHERE adult=0 AND type IN (" + strings.Join(localTypes, ",") + ") AND "
	switch {
	case id.imdb != "":
		hits, err = c.queryTitlesUnfiltered(ctx, "SELECT "+titleCols+where+"imdb=? LIMIT 2", id.imdb)
	case id.tmdb == 0 && id.tvdb != 0:
		hits, err = c.queryTitlesUnfiltered(ctx, "SELECT "+titleCols+where+"tvdb=? LIMIT 2", id.tvdb)
	default:
		hits, err = c.queryTitlesUnfiltered(ctx, "SELECT "+titleCols+where+"tmdb_id=? LIMIT 2", id.tmdb)
	}
	if err != nil || len(hits) > 0 || !boundedExplicitTMDB(ctx) || !c.TMDBConfigured() {
		return hits, err
	}

	language := c.config().Language
	if id.imdb != "" {
		hits, _ = c.cachedExplicitTMDBSearch(ctx, "explicit-imdb:"+language+":"+id.imdb, explicitTMDBSearchWait, func(work context.Context) ([]core.Title, error) {
			found, err := c.tmdb().FindByExternalID(work, "imdb_id", id.imdb)
			if err != nil || found == nil {
				return nil, err
			}
			return c.imdbSearchTitles(work, id.imdb, found), nil
		})
	} else if id.tmdb == 0 && id.tvdb != 0 {
		key := fmt.Sprintf("explicit-tvdb:%s:%d", language, id.tvdb)
		hits, _ = c.cachedExplicitTMDBSearch(ctx, key, explicitTMDBSearchWait, func(work context.Context) ([]core.Title, error) {
			found, err := c.tmdb().FindByExternalID(work, "tvdb_id", strconv.FormatInt(id.tvdb, 10))
			if err != nil || found == nil {
				return nil, err
			}
			var hits []core.Title
			for _, show := range found.TVResults {
				hit := c.tvToTitle(work, show)
				hit.IDs.TVDB = id.tvdb
				hits = append(hits, hit)
			}
			return hits, nil
		})
	} else {
		// Movie and TV IDs occupy separate namespaces. In an all-title
		// search an unqualified TMDB ID defaults to movie for the remote
		// lookup. TV-only searches and typed IDs/URLs select TV directly.
		isTV := tv && !movie
		key := fmt.Sprintf("explicit-tmdb:%s:%t:%d", language, isTV, id.tmdb)
		hits, _ = c.cachedExplicitTMDBSearch(ctx, key, explicitTMDBSearchWait, func(work context.Context) ([]core.Title, error) {
			hit, err := c.fetchSummary(work, isTV, id.tmdb)
			if err != nil {
				return nil, err
			}
			return []core.Title{hit}, nil
		})
	}
	hits = c.reloadSummaries(ctx, hits)
	var filtered []core.Title
	for _, hit := range hits {
		if (movie && hit.Type == core.TypeMovie) || (tv && hit.Type == core.TypeShow) {
			filtered = append(filtered, hit)
		}
	}
	return filtered, ctx.Err()
}

func (c *Catalog) imdbSearchTitles(ctx context.Context, id string, found *tmdb.FindResult) []core.Title {
	var hits []core.Title
	for _, movie := range found.MovieResults {
		hit := c.movieToTitle(ctx, movie)
		hit.IDs.IMDB = id
		hits = append(hits, hit)
	}
	for _, show := range found.TVResults {
		hit := c.tvToTitle(ctx, show)
		hit.IDs.IMDB = id
		hits = append(hits, hit)
	}
	return hits
}
