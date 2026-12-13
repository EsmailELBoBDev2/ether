package catalog

import "github.com/braedonsaunders/ether/internal/store"

func init() {
	const component = "catalog_browse_sort"
	store.RegisterAfter(component, "catalog")
	store.Register(component, 1, `
CREATE INDEX catalog_episode_title_index ON catalog_titles(sort_title,episode,key) WHERE type='episode' AND adult=0;
CREATE INDEX catalog_season_title_index ON catalog_titles(sort_title,season,key) WHERE type='season' AND adult=0;
CREATE INDEX catalog_browse_mixed_title ON catalog_titles(type,adult,sort_title,key);
CREATE INDEX catalog_browse_mixed_year ON catalog_titles(type,adult,year,sort_title,key);
`)
}
