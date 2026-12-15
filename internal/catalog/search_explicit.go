package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

const (
	explicitTMDBSearchWait = 1500 * time.Millisecond
	externalIDSearchWait   = 125 * time.Millisecond
)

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
	anime        string
	animeID      int64
	rejectedLink bool
	// personIMDB (nm...) or personTMDB names a person; search returns
	// the films and shows that credit them.
	personIMDB string
	personTMDB int64
}

func (id searchTitleID) valid() bool {
	return id.imdb != "" || id.tmdb != 0 || id.tvdb != 0 || id.animeID != 0 || id.person()
}

func (id searchTitleID) person() bool { return id.personIMDB != "" || id.personTMDB != 0 }

// personSearchLimit caps the titles one person id search returns.
const personSearchLimit = 40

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
	q := strings.ToLower(strings.TrimSpace(query))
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
	if validPersonIMDB(q) {
		return searchTitleID{personIMDB: q}
	}
	positive := func(text string) (int64, bool) {
		n, ok := parseProviderInt(text)
		return n, ok && n < core.AllocatedTitleBase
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
		if n, ok := strings.CutPrefix(text, "person:"); ok {
			if n, ok := positive(n); ok {
				return searchTitleID{personTMDB: n}
			}
			return searchTitleID{}
		}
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
	// TheTVDB series slugs have no numeric ID. Only the dereferrer and
	// legacy index URLs can be used without consulting TheTVDB.
	if host == "thetvdb.com" {
		var id searchTitleID
		switch {
		case len(parts) == 3 && parts[0] == "dereferrer" && parts[1] == "series":
			id = tvdb(parts[2])
		case u.Path == "" || u.Path == "/" || u.Path == "/index.php":
			values := u.Query()
			if values.Get("tab") == "series" && len(values["id"]) == 1 {
				id = tvdb(values.Get("id"))
			}
		}
		id.rejectedLink = !id.valid()
		return id
	}
	if db, ok := animeSearchHosts[host]; ok {
		var id searchTitleID
		switch {
		case db == "anidb" && len(parts) == 1 && strings.HasPrefix(parts[0], "a"):
			id = anime(db, parts[0][1:])
		case len(parts) >= 2 && parts[0] == "anime":
			id = anime(db, parts[1])
		}
		id.rejectedLink = !id.valid()
		return id
	}
	if len(parts) < 2 {
		return searchTitleID{}
	}
	switch {
	case (host == "imdb.com" || host == "m.imdb.com") && parts[0] == "title":
		return imdb(parts[1])
	case (host == "imdb.com" || host == "m.imdb.com") && parts[0] == "name":
		if validPersonIMDB(parts[1]) {
			return searchTitleID{personIMDB: parts[1]}
		}
	case host == "themoviedb.org":
		text, _, _ := strings.Cut(parts[1], "-")
		switch parts[0] {
		case "person":
			if n, ok := positive(text); ok {
				return searchTitleID{personTMDB: n}
			}
		case "movie":
			return tmdb(text, core.TypeMovie)
		case "tv":
			return tmdb(text, core.TypeShow)
		}
	}
	return searchTitleID{}
}

// IsExternalTitleSearch recognizes TVDB and anime ID searches, including
// provider links that must be rejected rather than passed to text providers.
func IsExternalTitleSearch(query string) bool {
	return parseSearchTitleID(query).external()
}

func (id searchTitleID) external() bool {
	return id.tvdb != 0 || id.animeID != 0 || id.rejectedLink
}

func (c *Catalog) searchByTitleID(ctx context.Context, id searchTitleID, wantMovie, wantTV bool) ([]core.Title, error) {
	wait := explicitTMDBSearchWait
	if id.external() && !core.SearchOfferWork(ctx) {
		wait = externalIDSearchWait
	}
	if id.rejectedLink {
		return nil, nil
	}
	if id.person() {
		return c.searchByPerson(ctx, id, wantMovie, wantTV)
	}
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
		// Check identities before excluding adult titles. Two rows with the
		// same provider ID cannot be disambiguated by viewer policy.
		hits, err = c.queryTitleRowsUnfiltered(ctx, "SELECT "+titleCols+" FROM catalog_titles WHERE type='show' AND tvdb=? LIMIT 2", id.tvdb)
		if err == nil && len(hits) > 0 {
			if len(hits) != 1 || hits[0].Adult {
				return nil, nil
			}
			return hits, c.hydrateSlice(ctx, hits)
		}
	default:
		hits, err = c.queryTitlesUnfiltered(ctx, "SELECT "+titleCols+where+"tmdb_id=? LIMIT 2", id.tmdb)
	}
	if err != nil || len(hits) > 0 || !boundedExplicitTMDB(ctx) || !c.TMDBConfigured() {
		return hits, err
	}

	language := c.config().Language
	if id.imdb != "" {
		hits, _ = c.cachedExplicitTMDBSearch(ctx, "explicit-imdb:"+language+":"+id.imdb, wait, func(work context.Context) ([]core.Title, error) {
			found, err := c.tmdb().FindByExternalID(work, "imdb_id", id.imdb)
			if err != nil || found == nil {
				return nil, err
			}
			return c.imdbSearchTitles(work, id.imdb, found), nil
		})
	} else if id.tmdb == 0 && id.tvdb != 0 {
		key := fmt.Sprintf("explicit-tvdb:%s:%d", language, id.tvdb)
		hits, _ = c.cachedExplicitTMDBSearch(ctx, key, wait, func(work context.Context) ([]core.Title, error) {
			found, err := c.tmdb().FindByExternalID(work, "tvdb_id", strconv.FormatInt(id.tvdb, 10))
			if err != nil || found == nil {
				return nil, err
			}
			if len(found.TVResults) != 1 || found.TVResults[0].ID <= 0 ||
				found.TVResults[0].ID >= core.AllocatedTitleBase || found.TVResults[0].Adult {
				return nil, nil
			}
			hit := c.tvToTitle(work, found.TVResults[0])
			hit.IDs.TVDB = id.tvdb
			return []core.Title{hit}, nil
		})
	} else {
		// Movie and TV IDs occupy separate namespaces. In an all-title
		// search an unqualified TMDB ID defaults to movie for the remote
		// lookup. TV-only searches and typed IDs/URLs select TV directly.
		isTV := tv && !movie
		key := fmt.Sprintf("explicit-tmdb:%s:%t:%d", language, isTV, id.tmdb)
		hits, _ = c.cachedExplicitTMDBSearch(ctx, key, wait, func(work context.Context) ([]core.Title, error) {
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
		if id.tmdb == 0 && id.tvdb != 0 {
			if hit.IDs.TVDB != 0 && hit.IDs.TVDB != id.tvdb {
				continue
			}
			hit.IDs.TVDB = id.tvdb
		}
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

// searchByPerson answers an IMDb or TMDB person id with the films and shows
// that credit the person, most popular first. Credits already stored answer
// offline; otherwise TMDB's combined credits are read once (cached like the
// other explicit lookups) and the person's credits are stored for later.
func (c *Catalog) searchByPerson(ctx context.Context, id searchTitleID, wantMovie, wantTV bool) ([]core.Title, error) {
	var types []core.MediaType
	if wantMovie {
		types = append(types, core.TypeMovie)
	}
	if wantTV {
		types = append(types, core.TypeShow)
	}
	if len(types) == 0 {
		return nil, nil
	}
	stored := func(person int64) ([]core.Title, error) {
		keys, err := c.PersonCreditKeys(ctx, person, types, personSearchLimit)
		if err != nil {
			return nil, err
		}
		var out []core.Title
		for _, key := range keys {
			if t, err := c.Get(ctx, key); err == nil && t != nil {
				out = append(out, *t)
			}
		}
		return out, nil
	}
	var local []core.Title
	if id.personTMDB != 0 {
		var err error
		if local, err = stored(id.personTMDB); err != nil || len(local) >= 8 {
			return local, err
		}
	}
	client := c.tmdb()
	pc, ok := client.(personCreditsTMDB)
	if !ok || !boundedExplicitTMDB(ctx) || !c.TMDBConfigured() {
		return local, nil
	}
	key := fmt.Sprintf("explicit-person:%s:%d:%s:%v:%v", c.config().Language, id.personTMDB, id.personIMDB, wantMovie, wantTV)
	hits, _ := c.cachedExplicitTMDBSearch(ctx, key, explicitTMDBSearchWait, func(work context.Context) ([]core.Title, error) {
		person := id.personTMDB
		if person == 0 {
			found, err := client.FindByExternalID(work, "imdb_id", id.personIMDB)
			if err != nil || found == nil || len(found.PersonResults) == 0 {
				return nil, err
			}
			person = found.PersonResults[0].ID
		}
		credits, err := pc.PersonCombinedCredits(work, person)
		if err != nil || credits == nil {
			return nil, err
		}
		c.ensurePersonCredits(context.WithoutCancel(work), person)
		return c.personCreditTitles(work, credits, wantMovie, wantTV), nil
	})
	if len(hits) == 0 {
		return local, nil
	}
	return hits, nil
}

// personCreditTitles turns a person's combined credits into released,
// non-adult titles above the catalogue threshold: acting roles and the
// directing and writing crew credits, most popular first.
func (c *Catalog) personCreditTitles(ctx context.Context, credits *tmdb.PersonCombinedCredits, wantMovie, wantTV bool) []core.Title {
	now := c.now()
	type ranked struct {
		title      core.Title
		popularity float64
	}
	var works []ranked
	seen := map[core.RatingKey]bool{}
	add := func(w tmdb.PersonCredit) {
		var t core.Title
		switch {
		case w.MediaType == "movie" && wantMovie:
			t = c.movieToTitle(ctx, w.AsMovie())
		case w.MediaType == "tv" && wantTV:
			t = c.tvToTitle(ctx, w.AsTV())
		default:
			return
		}
		if t.Key == 0 || seen[t.Key] || t.Adult || !t.IsReleased(now) || !c.meetsThreshold(t) {
			return
		}
		seen[t.Key] = true
		works = append(works, ranked{title: t, popularity: w.Popularity})
	}
	for _, w := range credits.Cast {
		add(w)
	}
	for _, w := range credits.Crew {
		switch strings.ToLower(strings.TrimSpace(w.Job)) {
		case "director", "writer", "screenplay", "author", "novel", "story", "teleplay", "creator":
			add(w)
		}
	}
	sort.SliceStable(works, func(i, j int) bool { return works[i].popularity > works[j].popularity })
	if len(works) > personSearchLimit {
		works = works[:personSearchLimit]
	}
	out := make([]core.Title, len(works))
	for i, w := range works {
		out[i] = w.title
	}
	return out
}
