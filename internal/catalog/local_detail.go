package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/reqmemo"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

type minimumPageKey struct{}

// localDetail reads stored pages immediately. Only the first open may fetch
// the one provider payload needed for that page; the rest belongs to one
// deduplicated show-discovery job. Its season flights are shared with demand.
func (c *Catalog) localDetail(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	if !c.TMDBConfigured() {
		return c.StoredTitle(ctx, key)
	}
	if key.Kind() == core.KindSeason {
		// Metadata can still display a season summary while its episode list
		// is unavailable. Explicit episode reads check the same fill's result.
		fillErr := c.ensureSeasonPage(ctx, key)
		if errors.Is(fillErr, context.Canceled) {
			return nil, fillErr
		}
		if title, readErr := c.StoredTitle(ctx, key); readErr == nil || fillErr == nil {
			return title, readErr
		}
		return nil, fillErr
	}
	lookup := ctx
	if key.Kind() == core.KindShow {
		lookup = context.WithValue(ctx, minimumPageKey{}, true)
	}
	stored, err := c.loadByKey(lookup, key)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}

	if err == nil && (stored.detail || key.Kind() == core.KindEpisode) {
		if !core.CompleteEpisodeList(ctx, key) {
			c.loadSeasonsLater(ctx, key.TMDB(), nil)
		}
		return &stored.t, nil
	}
	refresh := showRefreshKey(key.TMDB())
	if key.Kind() != core.KindShow {
		refresh = seasonRefreshKey(key.TMDB(), key.Season())
	}
	fillErr := c.refreshMissError(refresh)
	if fillErr == nil {
		fillErr = c.waitForPublication(ctx, refresh, func(bg context.Context) error {
			// A queued viewer may win admission just after another flight
			// committed. Recheck the row itself before spending an API call.
			var detailed int
			e := c.db.QueryRowContext(bg, `SELECT detail FROM catalog_titles WHERE key=?`, int64(key)).Scan(&detailed)
			if e == nil && (detailed != 0 || key.Kind() == core.KindEpisode) {
				return nil
			}
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if key.Kind() == core.KindEpisode {
				return c.writeSeasonPage(bg, key)
			}
			d, e := c.tmdb().TVDetails(bg, key.TMDB())
			if e != nil {
				return e
			}
			title := c.tvDetailsToTitle(bg, d)
			items := []upsertItem{{t: title, o: upsertOpts{detail: true, browsable: c.meetsThreshold(title)}}}
			var seasons []core.Title
			for _, summary := range d.Seasons {
				if !episodeKeyFits(summary.SeasonNumber, 0) {
					continue
				}
				seasons = append(seasons, seasonToTitle(title, summary))
			}
			if err := c.dateSeasonSummaries(bg, title, d, seasons); err != nil {
				return err
			}
			for _, season := range seasons {
				items = append(items, upsertItem{t: season, o: upsertOpts{airDates: true}})
			}
			if err := c.writeLocalPage(bg, items, true); err != nil {
				return err
			}
			signalHydrationPublication(bg)
			return nil
		})
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(fillErr, context.Canceled) {
		return nil, fillErr
	}
	if key.Kind() == core.KindShow {
		title, err := c.showAfterColdWait(lookup, key, fillErr)
		if err == nil && !core.CompleteEpisodeList(ctx, key) {
			c.loadSeasonsLater(ctx, key.TMDB(), nil)
		}
		return title, err
	}
	title, readErr := c.StoredTitle(lookup, key)
	if readErr == nil {
		if !core.CompleteEpisodeList(ctx, key) {
			c.loadSeasonsLater(ctx, key.TMDB(), nil)
		}
		return title, nil
	}
	if !errors.Is(readErr, core.ErrNotFound) {
		return nil, readErr
	}
	if fillErr != nil {
		return nil, coldPublicationError(fillErr)
	}
	return nil, readErr
}

// coldShowSeasons includes premiered summaries while their episode mirrors
// are pending. Both row types come from the same indexed season read.
func (c *Catalog) coldShowSeasons(ctx context.Context, show *core.Title) ([]core.Title, error) {
	read := func() ([]core.Title, error) {
		items, err := c.seasonsOfShowMode(ctx, show.Key.TMDB(), true)
		if err != nil || len(items) > 0 {
			return items, err
		}
		return c.seasonsFromStoredEpisodes(ctx, *show, nil)
	}
	items, err := read()
	if err != nil {
		return nil, err
	}

	// A legacy writer could commit a show without its season summaries.
	// Repair that gap using the same publication flight as a cold open.
	refresh := showRefreshKey(show.Key.TMDB())
	if len(items) == 0 && show.ChildCount > 0 {
		hasSummaries := func(readCtx context.Context) (bool, error) {
			var stored bool
			err := c.db.QueryRowContext(readCtx, `SELECT EXISTS(SELECT 1`+c.indexedSeasonSummaries()+`)`, show.Key).Scan(&stored)
			return stored, err
		}
		stored, err := hasSummaries(ctx)
		if err != nil {
			return nil, err
		}
		if !stored {
			err := c.refreshMissError(refresh)
			if err == nil {
				err = c.waitForPublication(ctx, refresh, func(bg context.Context) error {
					if stored, err := hasSummaries(bg); stored || err != nil {
						return err
					}
					return c.fetchShowDetails(bg, show.Key.TMDB())
				})
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var readErr error
			items, readErr = read()
			if readErr != nil || len(items) > 0 {
				return items, readErr
			}
			if err != nil {
				return nil, coldPublicationError(err)
			}
		}
	}
	if !core.CompleteEpisodeList(ctx, show.Key) {
		running, loadErr := c.loadSeasonsLater(ctx, show.Key.TMDB(), nil)
		for _, item := range items {
			if !item.SeasonSummaryOnly {
				continue
			}
			if running {
				core.ReportDetailPending(ctx, show.Key, "episodes")
				break
			}
			if loadErr != nil {
				return items, ctx.Err()
			}
			// The job completed between the first read and admission.
			return read()
		}
	}
	return items, nil
}

// Legacy mirrors can have episodes without a season row. Build the missing
// season metadata in memory, using the same release and pin gates as its
// episode page. A stored season row remains authoritative.
func (c *Catalog) seasonsFromStoredEpisodes(ctx context.Context, show core.Title, season *int) ([]core.Title, error) {
	now := c.now()
	query := `SELECT ep.season, COUNT(*), COALESCE(MIN(NULLIF(ep.season_title,'')),''),
		MIN(CASE WHEN ep.release_known=1 AND ep.released_ts<=? THEN ep.released_ts END)
		FROM catalog_titles AS ep` + c.indexedBy("catalog_titles_show") + `
		WHERE ep.show_key=? AND ep.type='episode' AND ep.key<5000000000000000 AND ep.adult=0
		AND ep.season>=0 AND ep.season<1000 AND ` + c.orPlaybackPin("ep", "(ep.release_known=1 AND ep.released_ts<=?)") + `
		AND NOT EXISTS (SELECT 1 FROM catalog_titles s WHERE s.show_key=ep.show_key AND s.season=ep.season AND s.type='season')`
	args := []any{now.Unix(), show.Key, now.Unix()}
	if season != nil {
		query += ` AND ep.season=?`
		args = append(args, *season)
	}
	rows, err := store.QueryRead(ctx, c.metadataReader(ctx), query+` GROUP BY ep.season ORDER BY ep.season`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	show.IDs.TMDB = show.Key.TMDB()
	var items []core.Title
	for rows.Next() {
		var summary tmdb.SeasonSummary
		var released sql.NullInt64
		if err := rows.Scan(&summary.SeasonNumber, &summary.EpisodeCount, &summary.Name, &released); err != nil {
			return nil, err
		}
		title := seasonToTitle(show, summary)
		if released.Valid {
			title.Released = time.Unix(released.Int64, 0).UTC()
			title.Year = title.Released.Year()
		}
		title.LeafCount = title.ChildCount
		items = append(items, title)
	}
	return items, rows.Err()
}

func (c *Catalog) showAfterColdWait(ctx context.Context, key core.RatingKey, fillErr error) (*core.Title, error) {
	if errors.Is(fillErr, context.Canceled) {
		return nil, fillErr
	}
	stored, err := c.loadByKey(ctx, key)
	if err == nil && stored.detail {
		return &stored.t, nil
	}
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	if fillErr != nil {
		return nil, coldPublicationError(fillErr)
	}
	return nil, core.ErrNotFound
}

func (c *Catalog) indexedSeasonSummaries() string {
	return ` FROM catalog_titles` + c.indexedBy("catalog_titles_show") + ` WHERE type='season' AND show_key=?`
}

// The discovery job owns show seasons and episodes. A completed season must
// not inherit pending work belonging to the show's other seasons.
func (c *Catalog) reportDetailPending(ctx context.Context, key core.RatingKey) {
	if key.Kind() != core.KindShow && key.Kind() != core.KindSeason {
		return
	}
	c.hydrateMu.Lock()
	running := c.seasonLoading[key.TMDB()] != nil
	show := c.hydrating[showRefreshKey(key.TMDB())]
	season := c.hydrating[seasonRefreshKey(key.TMDB(), key.Season())]
	showFlight := show != nil && !show.isPublished()
	seasonFlight := season != nil && !season.isPublished()
	c.hydrateMu.Unlock()
	if key.Kind() == core.KindShow {
		if showFlight {
			core.ReportDetailPending(ctx, key, "seasons", "episodes")
		}
		return
	}
	c.cacheMu.RLock()
	cached, ok := c.titleCache[key]
	missing := ok && cached.gen == c.writeGen.Load() && !cached.st.detail
	c.cacheMu.RUnlock()
	if seasonFlight || (running && missing) {
		core.ReportDetailPending(ctx, key, "episodes")
	}
}

// seasonPageReady uses the stored provider count, before read-time aired
// counts are applied. A detailed season may have gained episodes since its
// last full fetch. A detailed season with zero episodes is a valid empty page.
func (c *Catalog) seasonPageReady(ctx context.Context, key core.RatingKey) (bool, error) {
	var count int
	var detailed bool
	var manualType string
	err := c.db.QueryRowContext(ctx, `SELECT detail, child_count, manual_type FROM catalog_titles WHERE key=?`, int64(key)).Scan(&detailed, &count, &manualType)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if manualType == "season" {
		return true, nil
	}
	if !detailed || count == 0 {
		return detailed, nil
	}
	return c.seasonMirrored(ctx, key.TMDB(), key.Season(), count)
}

func (c *Catalog) ensureSeasonPage(ctx context.Context, key core.RatingKey) error {
	if !c.TMDBConfigured() {
		return nil
	}
	// Keep the outcome, including a pending fill, for this request.
	// A parent metadata lookup and its children share one wait.
	type result struct{ err error }
	page, _ := reqmemo.Do(ctx, fmt.Sprintf("catalog:ensure-season-page:%p:%d", c, key), func() (result, error) {
		return result{err: c.fillSeasonPage(ctx, key)}, nil
	})
	return page.err
}

func (c *Catalog) fillSeasonPage(ctx context.Context, key core.RatingKey) error {
	ready, err := c.seasonPageReady(ctx, key)
	if err != nil {
		return err
	}
	if ready {
		c.refreshOpenSeason(ctx, key)
		return nil
	}
	refresh := seasonRefreshKey(key.TMDB(), key.Season())
	if miss := c.refreshMissError(refresh); miss != nil {
		return coldPublicationError(miss)
	}
	// An explicit season page needs the completed local episode mirror.
	err = c.waitForPublication(ctx, refresh, func(bg context.Context) error {
		ready, err := c.seasonPageReady(bg, key)
		if ready || err != nil {
			return err
		}
		return c.writeSeasonPage(bg, key)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return err
	}

	// A background refresh can race the deadline or finish with an error
	// after publishing the data. Read the committed state before replying.
	ready, readErr := c.seasonPageReady(ctx, key)
	if ready || readErr != nil {
		return readErr
	}
	if err == nil {
		return core.ErrNotAvailable
	}
	return coldPublicationError(err)
}

// Refresh a warm on-demand page through the same bounded flight as a cold
// fill. Keep serving its mirrored rows while TMDB catches up.
func (c *Catalog) refreshOpenSeason(ctx context.Context, key core.RatingKey) {
	if key.Allocated() || c.refreshMissed(seasonRefreshKey(key.TMDB(), key.Season())) {
		return
	}
	var detailAt int64
	var active, missingAir bool
	err := c.db.QueryRowContext(ctx, `SELECT season.detail_at,
		(season.season>0 AND LOWER(series.status)='returning series' AND series.child_count<=season.season),
		EXISTS(SELECT 1 FROM catalog_titles ep
		 LEFT JOIN catalog_episode_provider_air p ON p.key=ep.key
		 WHERE ep.show_key=series.key AND ep.season=season.season AND ep.type='episode'
		 AND ep.key<5000000000000000 AND ep.manual_type='' AND p.key IS NULL)
		FROM catalog_titles season JOIN catalog_titles series ON series.key=?
		WHERE season.key=? AND season.manual_type=''`, key.Parent(), key).Scan(&detailAt, &active, &missingAir)
	// Earlier cold fills mirrored episodes without their provider-air rows.
	// Refresh them through the shared season flight, including finished seasons.
	if err != nil || (!missingAir && (!active || !c.activeSeasonDatesDue(ctx, key, time.Unix(detailAt, 0)))) {
		return
	}
	if show, err := c.StoredTitle(ctx, key.Parent()); err == nil {
		_ = c.refreshSeason(ctx, key.TMDB(), show, key.Season(), 0, seasonRefreshOptions{})
	}
}

func (c *Catalog) writeSeasonPage(ctx context.Context, key core.RatingKey) error {
	show := core.Title{Key: core.ShowKey(key.TMDB()), Type: core.TypeShow, IDs: core.IDs{TMDB: key.TMDB()}}
	if parent, e := c.StoredTitle(ctx, show.Key); e == nil {
		show = *parent
	}
	d, e := c.tmdb().SeasonDetails(ctx, key.TMDB(), key.Season())
	if e != nil {
		return e
	}
	if err := c.storeColdSeasonDetails(ctx, &show, d); err != nil {
		return err
	}
	signalHydrationPublication(ctx)
	// Prepare scene numbering as on the regular season refresh path, so
	// Play can use the cached crosswalk as soon as it has been built.
	if !core.MetadataRefreshRequested(ctx) {
		c.cacheReleaseCrosswalk(ctx, &show, tmdbAired)
	}
	return nil
}

// Publish the season and all its episodes together. Cold show discovery
// shares this writer with an explicit season open.
func (c *Catalog) storeColdSeasonDetails(ctx context.Context, show *core.Title, d *tmdb.SeasonDetails) error {
	season := seasonToTitle(*show, tmdbSeasonSummary(d))
	var episodes []core.Title
	for _, ep := range d.Episodes {
		if !episodeKeyFits(ep.SeasonNumber, ep.EpisodeNumber) {
			continue
		}
		row := episodeToTitle(*show, d.Name, ep)
		episodes = append(episodes, row)
	}
	dateSeasonFromAiredEpisodes(&season, episodes, c.now())
	season.ChildCount = len(episodes)
	items := []upsertItem{{t: season, o: upsertOpts{detail: true, airDates: true}}}
	for _, row := range episodes {
		items = append(items, upsertItem{t: row, o: upsertOpts{airDates: true}})
	}
	return c.writeLocalPage(ctx, items, false)
}
