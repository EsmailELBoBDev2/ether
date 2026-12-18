package app

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

var _ frontend.ArrReleaseDateCatalog = (*availabilityCatalog)(nil)

// Identity lookups, presentation facts and metadata sources retain their
// original catalogue contracts. Paged admission is handled by availabilityCatalog.

func (c *availabilityCatalog) AiredEpisodeTallies(ctx context.Context, userID int64, shows []core.RatingKey, settled time.Time, judge []core.RatingKey) (map[core.RatingKey]core.AiredEpisodeTally, error) {
	return c.Catalog.AiredEpisodeTallies(ctx, userID, shows, settled, judge)
}

func (c *availabilityCatalog) ArrLibraryDownloadedMany(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]bool, error) {
	return c.Catalog.ArrLibraryDownloadedMany(ctx, keys)
}

func (c *availabilityCatalog) ArrLibraryDownloaded(ctx context.Context, key core.RatingKey) bool {
	return c.Catalog.ArrLibraryDownloaded(ctx, key)
}

func (c *availabilityCatalog) BrowsePlaylistInSQL() bool {
	return c.Catalog.BrowsePlaylistInSQL()
}

func (c *availabilityCatalog) ByExternalID(ctx context.Context, source, id string) (*core.Title, error) {
	return c.Catalog.ByExternalID(ctx, source, id)
}

func (c *availabilityCatalog) CachedGet(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	return c.Catalog.CachedGet(ctx, key)
}

func (c *availabilityCatalog) CachedGetMany(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.CachedGetMany(ctx, keys)
}

func (c *availabilityCatalog) CachedTitles(ctx context.Context, keys []core.RatingKey) ([]core.Title, error) {
	return c.Catalog.CachedTitles(ctx, keys)
}

func (c *availabilityCatalog) CachedVisibilityRows(ctx context.Context, keys []core.RatingKey, facts core.TitleFacts) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.CachedVisibilityRows(ctx, keys, facts)
}

func (c *availabilityCatalog) Collection(ctx context.Context, tmdbCollection int64) (string, []core.Title, error) {
	return c.Catalog.Collection(ctx, tmdbCollection)
}

func (c *availabilityCatalog) ContinueEpisodes(ctx context.Context, episodes []core.RatingKey) (map[core.RatingKey]*core.Title, error) {
	return c.Catalog.ContinueEpisodes(ctx, episodes)
}

func (c *availabilityCatalog) DiscoveryVisibleForLibrary(f core.Filter, u *core.User, t *core.Title) bool {
	return c.Catalog.DiscoveryVisibleForLibrary(f, u, t)
}

func (c *availabilityCatalog) DiscoveryVisibleForViewer(u *core.User, t *core.Title) bool {
	return c.Catalog.DiscoveryVisibleForViewer(u, t)
}

func (c *availabilityCatalog) Get(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	return c.Catalog.Get(ctx, key)
}

func (c *availabilityCatalog) HasPlaybackPin(key core.RatingKey) bool {
	return c.Catalog.HasPlaybackPin(key)
}

func (c *availabilityCatalog) HomeGroupEpisodes(ctx context.Context, shows []core.RatingKey) (map[core.RatingKey][]core.Title, error) {
	return c.Catalog.HomeGroupEpisodes(ctx, shows)
}

func (c *availabilityCatalog) KeysByProviderID(ctx context.Context, source, id string, types []core.MediaType) ([]core.RatingKey, error) {
	return c.Catalog.KeysByProviderID(ctx, source, id, types)
}

func (c *availabilityCatalog) List(ctx context.Context, list string, t core.MediaType, limit int) ([]core.Title, error) {
	return c.Catalog.List(ctx, list, t, limit)
}

func (c *availabilityCatalog) LoadRowFacts(ctx context.Context, titles []core.Title) []core.Title {
	return c.Catalog.LoadRowFacts(ctx, titles)
}

func (c *availabilityCatalog) LocalFileAddedTimes(ctx context.Context, library core.LibraryID, keys []core.RatingKey) (map[core.RatingKey]int64, error) {
	return c.Catalog.LocalFileAddedTimes(ctx, library, keys)
}

func (c *availabilityCatalog) LocalLibraryTitles(ctx context.Context, f core.Filter, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.LocalLibraryTitles(ctx, f, keys)
}

func (c *availabilityCatalog) LocalSearchMemberships(ctx context.Context, query string, sources []string, limit int) (map[string]map[core.RatingKey]float64, error) {
	return c.Catalog.LocalSearchMemberships(ctx, query, sources, limit)
}

func (c *availabilityCatalog) MemoryTitle(ctx context.Context, key core.RatingKey) (t *core.Title, stored bool, err error) {
	return c.Catalog.MemoryTitle(ctx, key)
}

func (c *availabilityCatalog) MirrorCounts(ctx context.Context) (episodes, collections int, err error) {
	return c.Catalog.MirrorCounts(ctx)
}

func (c *availabilityCatalog) NextEpisode(ctx context.Context, episode core.RatingKey) (*core.Title, error) {
	return c.Catalog.NextEpisode(ctx, episode)
}

func (c *availabilityCatalog) OwnedShowEpisodeKeys(ctx context.Context, source string, shows []core.RatingKey) (map[core.RatingKey]map[int][]core.RatingKey, error) {
	return c.Catalog.OwnedShowEpisodeKeys(ctx, source, shows)
}

func (c *availabilityCatalog) PersistsArtwork(ctx context.Context, key core.RatingKey) bool {
	return c.Catalog.PersistsArtwork(ctx, key)
}

func (c *availabilityCatalog) PersonByTMDB(ctx context.Context, person int64) (core.Person, []string, core.RatingKey, error) {
	return c.Catalog.PersonByTMDB(ctx, person)
}

func (c *availabilityCatalog) PersonCreditKeys(ctx context.Context, person int64, types []core.MediaType, limit int) ([]core.RatingKey, error) {
	return c.Catalog.PersonCreditKeys(ctx, person, types, limit)
}

func (c *availabilityCatalog) PersonCreditTitles(ctx context.Context, persons []int64, types []core.MediaType, limit int, facts core.TitleFacts) (map[int64][]core.PersonCredit, map[core.RatingKey]core.Title, error) {
	return c.Catalog.PersonCreditTitles(ctx, persons, types, limit, facts)
}

func (c *availabilityCatalog) PlaylistTitleRows(ctx context.Context, keys []core.RatingKey, facts core.TitleFacts) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.PlaylistTitleRows(ctx, keys, facts)
}

func (c *availabilityCatalog) PreloadStored(ctx context.Context, keys []core.RatingKey) {
	c.Catalog.PreloadStored(ctx, keys)
}

func (c *availabilityCatalog) ResolveEpisode(ctx context.Context, show core.RatingKey, season, episode int) (core.RatingKey, error) {
	return c.Catalog.ResolveEpisode(ctx, show, season, episode)
}

func (c *availabilityCatalog) ResolveShowParents(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.ResolveShowParents(ctx, keys)
}

func (c *availabilityCatalog) ResolveStoredShowParents(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.ResolveStoredShowParents(ctx, keys)
}

func (c *availabilityCatalog) ScheduledEpisodes(ctx context.Context, key core.RatingKey) ([]core.Title, error) {
	return c.Catalog.ScheduledEpisodes(ctx, key)
}

func (c *availabilityCatalog) SearchListDetails(ctx context.Context, items []core.Title) ([]core.Title, error) {
	return c.Catalog.SearchListDetails(ctx, items)
}

func (c *availabilityCatalog) SearchPeople(ctx context.Context, terms []string, limit int) ([]core.Person, error) {
	return c.Catalog.SearchPeople(ctx, terms, limit)
}

func (c *availabilityCatalog) SearchVisible(t *core.Title) bool {
	return c.Catalog.SearchVisible(t)
}

func (c *availabilityCatalog) SearchVisibleInScope(ctx context.Context, t *core.Title) bool {
	return c.Catalog.SearchVisibleInScope(ctx, t)
}

func (c *availabilityCatalog) SessionTitles(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.SessionTitles(ctx, keys)
}

func (c *availabilityCatalog) Similar(ctx context.Context, key core.RatingKey, limit int) ([]core.Title, error) {
	return c.Catalog.Similar(ctx, key, limit)
}

func (c *availabilityCatalog) StoredGrandchildren(ctx context.Context, shows []core.RatingKey) (map[core.RatingKey][]core.Title, error) {
	return c.Catalog.StoredGrandchildren(ctx, shows)
}

func (c *availabilityCatalog) StoredEpisodeCandidates(ctx context.Context, shows []core.RatingKey) (map[core.RatingKey][]core.Title, error) {
	return c.Catalog.StoredEpisodeCandidates(ctx, shows)
}

func (c *availabilityCatalog) StoredHistoryTitles(ctx context.Context, keys []core.RatingKey) ([]core.Title, error) {
	return c.Catalog.StoredHistoryTitles(ctx, keys)
}

func (c *availabilityCatalog) StoredTitle(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	return c.Catalog.StoredTitle(ctx, key)
}

func (c *availabilityCatalog) StoredShowArtworkParents(ctx context.Context, keys []core.RatingKey) (map[core.RatingKey]core.Title, error) {
	return c.Catalog.StoredShowArtworkParents(ctx, keys)
}

func (c *availabilityCatalog) SupportVisibility(ctx context.Context, key core.RatingKey) (*core.Title, string, error) {
	return c.Catalog.SupportVisibility(ctx, key)
}

func (c *availabilityCatalog) TitleOpenable(t *core.Title) bool {
	return c.Catalog.TitleOpenable(t)
}

func (c *availabilityCatalog) TitledBackdrop(ctx context.Context, key core.RatingKey) (string, string) {
	return c.Catalog.TitledBackdrop(ctx, key)
}

func (c *availabilityCatalog) UndatedSearchHit(ctx context.Context, key core.RatingKey) bool {
	return c.Catalog.UndatedSearchHit(ctx, key)
}

func (c *availabilityCatalog) WriteGeneration() uint64 {
	return c.Catalog.WriteGeneration()
}
