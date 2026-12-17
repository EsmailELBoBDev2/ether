package catalog

import (
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "catalog_browse_sort"
	store.RegisterAfter(component, "catalog")
	store.Register(component, 1, `
CREATE INDEX catalog_episode_title_index ON catalog_titles(sort_title,episode,key) WHERE type='episode' AND adult=0;
CREATE INDEX catalog_season_title_index ON catalog_titles(sort_title,season,key) WHERE type='season' AND adult=0;
CREATE INDEX catalog_episode_number_asc ON catalog_titles(episode,key) WHERE type='episode' AND adult=0;
CREATE INDEX catalog_episode_number_desc ON catalog_titles(episode DESC,key) WHERE type='episode' AND adult=0;
CREATE INDEX catalog_season_number_asc ON catalog_titles(season,key) WHERE type='season' AND adult=0;
CREATE INDEX catalog_season_number_desc ON catalog_titles(season DESC,key) WHERE type='season' AND adult=0;
CREATE INDEX catalog_browse_mixed_year ON catalog_titles(type,adult,year,sort_title,key);
`)
	// Revision 2 was shipped to the verification branch. Its index competed
	// with primary-key lookups in unrelated reads.
	store.Register(component, 2, "SELECT 1;")
	store.Register(component, 3, "DROP INDEX IF EXISTS catalog_titles_rating_key_page;")
	store.Register(component, 4, "SELECT 1;")
	// The positive rating-key expression belongs to this page query alone.
	// A key equality or range in another query cannot imply the cast
	// predicate, so these indexes cannot compete with its point lookups.
	store.RegisterDialect(component, 4, store.Postgres, `
CREATE INDEX catalog_titles_plex_key_type ON catalog_titles(type,key)
    INCLUDE (browsable,release_known,released_ts,show_key,season,child_count,manual_type)
    WHERE adult=0 AND CAST(key AS NUMERIC)>0;
CREATE INDEX catalog_titles_plex_key_roots ON catalog_titles(key)
    INCLUDE (type,browsable,release_known,released_ts)
    WHERE adult=0 AND CAST(key AS NUMERIC)>0 AND type IN ('movie','show');
`)
}

func init() {
	const component = "catalog_plex_release_page"
	store.RegisterAfter(component, "catalog")
	store.Register(component, 1, `
CREATE INDEX catalog_plex_release_page_asc ON catalog_titles(type,adult,(released_ts=0),released_ts ASC,key DESC,browsable,release_known);
CREATE INDEX catalog_plex_release_page_desc ON catalog_titles(type,adult,(released_ts=0),released_ts DESC,key ASC,browsable,release_known);
`)
}

func plexReleasePageOrder(q core.BrowseQuery) (index, order string) {
	if q.Sort != core.SortReleased || len(q.SecondarySorts) != 0 ||
		(q.Filter.Type != core.TypeMovie && q.Filter.Type != core.TypeShow) ||
		q.AfterKey != 0 || q.Filter.IncludeKeys != nil || ownedLibrarySource(q.Filter) {
		return "", ""
	}
	if q.Desc {
		return "catalog_plex_release_page_desc", "(t.released_ts=0), t.released_ts DESC"
	}
	return "catalog_plex_release_page_asc", "(t.released_ts=0), t.released_ts ASC"
}
