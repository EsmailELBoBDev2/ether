package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
	var fillErr error
	if !c.refreshMissed(refresh) {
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
				return c.writeSeasonPage(bg, ctx, key)
			}
			d, e := c.tmdb().TVDetails(store.CarryQueryStats(bg, ctx), key.TMDB())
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
			return c.writeLocalPage(bg, items, true)
		})
	}
	if !core.CompleteEpisodeList(ctx, key) {
		c.loadSeasonsLater(ctx, key.TMDB(), nil)
	}
	title, readErr := c.StoredTitle(lookup, key)
	if readErr == nil {
		return title, nil
	}
	if !errors.Is(readErr, core.ErrNotFound) {
		return nil, readErr
	}
	if fillErr != nil {
		return nil, fillErr
	}
	return nil, readErr
}

// coldShowSeasons returns the current mirror and leaves episode discovery
// behind the response. Read undetailed summaries first so a season that
// commits between the two reads can also be found by the aired-count query.
func (c *Catalog) coldShowSeasons(ctx context.Context, show *core.Title) ([]core.Title, error) {
	read := func() ([]core.Title, error) {
		stubs, err := c.scanTitleKeys(ctx, `SELECT `+titleCols+c.indexedSeasonSummaries()+
			` AND detail=0 AND adult=0 AND child_count>0 AND release_known=1 AND released_ts<=? ORDER BY season`,
			show.Key, c.now().Unix())
		if err != nil {
			return nil, err
		}
		items, err := c.seasonsOfShow(ctx, show.Key.TMDB())
		if err != nil {
			return nil, err
		}
		listed := make(map[core.RatingKey]bool, len(items))
		for _, item := range items {
			listed[item.Key] = true
		}
		missing := slices.DeleteFunc(stubs, func(stub core.Title) bool { return listed[stub.Key] })
		if len(stubs) > 0 {
			core.ReportDetailPending(ctx, show.Key, "episodes")
		}
		if len(missing) > 0 {
			if err := c.hydrateShows(ctx, missing); err != nil {
				return nil, err
			}
			items = append(items, missing...)
			slices.SortFunc(items, func(a, b core.Title) int { return a.Season - b.Season })
		}
		return items, nil
	}
	items, err := read()
	if err != nil {
		return nil, err
	}

	// A legacy writer could commit a show without its season summaries.
	// Repair that gap using the same publication flight as a cold open.
	refresh := showRefreshKey(show.Key.TMDB())
	if len(items) == 0 && show.ChildCount > 0 && !c.refreshMissed(refresh) {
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
			err := c.waitForPublication(ctx, refresh, func(bg context.Context) error {
				if stored, err := hasSummaries(bg); stored || err != nil {
					return err
				}
				return c.fetchShowDetails(bg, show.Key.TMDB())
			})
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				core.ReportDetailPending(ctx, show.Key, "seasons", "episodes")
			}
			items, err = read()
			if err != nil {
				return nil, err
			}
		}
	}
	if !core.CompleteEpisodeList(ctx, show.Key) {
		c.loadSeasonsLater(ctx, show.Key.TMDB(), nil)
	}
	return items, nil
}

func (c *Catalog) showAfterColdWait(ctx context.Context, key core.RatingKey) (*core.Title, error) {
	stored, err := c.loadByKey(ctx, key)
	if err == nil {
		return &stored.t, nil
	}
	if errors.Is(err, core.ErrNotFound) {
		return nil, fmt.Errorf("%w: %w", core.ErrNotFound, core.ErrDetailPending)
	}
	return nil, err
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
	showFlight := key.Kind() == core.KindShow && c.hydrating[showRefreshKey(key.TMDB())] != nil
	seasonFlight := c.hydrating[seasonRefreshKey(key.TMDB(), key.Season())] != nil
	c.hydrateMu.Unlock()
	if key.Kind() == core.KindShow {
		if running || showFlight {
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
	if c.refreshMissed(refresh) {
		return core.ErrNotAvailable
	}
	// An explicit season page needs the completed local episode mirror.
	err = c.waitForPublication(ctx, refresh, func(bg context.Context) error {
		ready, err := c.seasonPageReady(bg, key)
		if ready || err != nil {
			return err
		}
		return c.writeSeasonPage(bg, ctx, key)
	})
	if ctx.Err() != nil {
		return ctx.Err()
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
	if err != errHydrating && errors.Is(err, core.ErrNotFound) {
		return err
	}
	return fmt.Errorf("%w: %v", core.ErrNotAvailable, err)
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

func (c *Catalog) writeSeasonPage(worker, request context.Context, key core.RatingKey) error {
	// The open waits for this provider call. Attribute that work to the
	// request while keeping the shared fill's lifetime and database pools.
	// Only the worker reads and publishes the mirror.
	ctx := store.WithoutCatalogueRead(store.DetachQueryStats(worker))
	show := core.Title{Key: core.ShowKey(key.TMDB()), Type: core.TypeShow, IDs: core.IDs{TMDB: key.TMDB()}}
	if parent, e := c.StoredTitle(ctx, show.Key); e == nil {
		show = *parent
	}
	d, e := c.tmdb().SeasonDetails(store.CarryQueryStats(ctx, request), key.TMDB(), key.Season())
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
