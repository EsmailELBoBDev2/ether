package availability

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/store"
)

// probeDue executes one indexed due-items query against
// availability_title_checks_due and searches at most probeBatch gated titles
// per cycle within the configured daily allowances, popular/watchlisted first.
func (s *Service) probeDue(ctx context.Context, seedDiscovery bool) error {
	_, cfg := s.discoverySnap()
	if s.d.Search == nil || !cfg.Monitor {
		return nil
	}
	if seedDiscovery {
		if err := s.seedDueChecks(ctx, cfg); err != nil {
			return err
		}
	}
	if !s.hasGateTable {
		return nil
	}

	now := s.now()
	nowTS := now.Unix()
	input := s.discoverySnapshot()
	gp := input.gatePolicy
	probeEpisodes := store.BoolInt(cfg.ModeFor(hiddenShows) == config.ModePlayable)
	rows, err := s.db.QueryContext(ctx, `SELECT rating_key,kind,anchor_ts,window_end_ts,priority,state,next_check FROM availability_title_checks AS checks
 WHERE gate_policy=? AND next_check>0 AND next_check<=? AND state<>'found' AND (kind<>'episode' OR ?=1)
 AND NOT `+store.AvailabilityGateVisibleSQL("checks.rating_key")+` ORDER BY priority DESC,next_check ASC LIMIT ?`, gp, nowTS, probeEpisodes, gp, probeBatch)
	if err != nil {
		return err
	}
	type dueRow struct {
		key       core.RatingKey
		kind      string
		anchor    int64
		windowEnd int64
		priority  float64
		state     string
		next      int64
	}
	var due []dueRow
	for rows.Next() {
		var k int64
		var r dueRow
		if err := rows.Scan(&k, &r.kind, &r.anchor, &r.windowEnd, &r.priority, &r.state, &r.next); err != nil {
			rows.Close()
			return err
		}
		r.key = core.RatingKey(k)
		due = append(due, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(due) == 0 {
		return err
	}

	keys := make([]core.RatingKey, 0, len(due))
	for _, item := range due {
		if item.windowEnd == 0 || nowTS < item.windowEnd {
			keys = append(keys, item.key)
		}
	}
	open := s.visibleGateKeys(ctx, input.gatePolicy, keys)
	pending := keys[:0]
	for _, key := range keys {
		if !open[key] {
			pending = append(pending, key)
		}
	}
	var titles []core.Title
	if len(pending) > 0 {
		titles, err = s.d.Catalog.CachedTitles(ctx, pending)
		if err != nil {
			return err
		}
	}
	byKey := make(map[core.RatingKey]*core.Title, len(titles))
	for i := range titles {
		byKey[titles[i].Key] = &titles[i]
	}
	feeds := input.sources.byID
	// Check retained observations before spending a provider request on a
	// due title, including the first check after its gate policy changed.
	if err := s.reopenRetainedGates(offRequest(ctx), byKey, feeds, input, open); err != nil {
		return err
	}
	for _, item := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		basePrio := item.priority
		if basePrio >= firstLookPriorityBoost {
			basePrio -= firstLookPriorityBoost
		}
		if item.windowEnd > 0 && nowTS >= item.windowEnd {
			_, _ = s.db.ExecContext(ctx, `UPDATE availability_title_checks SET next_check=0,priority=? WHERE rating_key=? AND gate_policy=?`, basePrio, int64(item.key), gp)
			continue
		}
		if open[item.key] {
			_, _ = s.db.ExecContext(ctx, `UPDATE availability_title_checks SET next_check=0,state='found',reason='',priority=? WHERE rating_key=? AND gate_policy=?`, basePrio, int64(item.key), gp)
			continue
		}
		t := byKey[item.key]
		if t == nil || t.Adult {
			_, _ = s.db.ExecContext(ctx, `UPDATE availability_title_checks SET next_check=0,priority=? WHERE rating_key=? AND gate_policy=?`, basePrio, int64(item.key), gp)
			continue
		}
		if nowTS < item.anchor || !t.IsReleased(now) {
			nextAt := max(item.anchor, t.Released.Unix())
			if item.windowEnd > 0 && nextAt >= item.windowEnd {
				nextAt = 0
			}
			_, _ = s.db.ExecContext(ctx, `UPDATE availability_title_checks SET next_check=? WHERE rating_key=? AND gate_policy=?`, nextAt, int64(item.key), gp)
			continue
		}
		retry := item.state == "retry"
		// Keep the completed outcome and retry stage while work is leased.
		// An interruption leaves the same attempt due again after the lease.
		lease := s.now().Add(15 * time.Minute).Unix()
		res, err := s.db.ExecContext(ctx, `UPDATE availability_title_checks AS checks
 SET next_check=? WHERE rating_key=? AND next_check=? AND state=? AND gate_policy=? AND anchor_ts=?
 AND NOT `+store.AvailabilityGateVisibleSQL("checks.rating_key")+``,
			lease, int64(item.key), item.next, item.state, gp, item.anchor, gp)
		if err != nil {
			return err
		}
		if claimed, err := res.RowsAffected(); err != nil || claimed == 0 {
			continue
		}
		err = s.probeOneDue(ctx, *t, item.anchor, item.windowEnd, basePrio, retry, lease, input)
		if err != nil {
			if benign(err) {
				return err
			}
			s.log.Warn("title probe failed", "title", t.Title, "error", err)
		}
	}
	return nil
}

const (
	// probeBatch bounds the titles probed per monitor cycle (a minute).
	probeBatch = 10
	// probeSourceTimeout bounds one source's answer to a probe.
	probeSourceTimeout = 20 * time.Second
)

// probeOneDue asks one eligible source (or the search-only addon fleet) for t.
func (s *Service) probeOneDue(ctx context.Context, t core.Title, anchorTS, windowEndTS int64, basePrio float64, retry bool, lease int64, input discoverySnapshot) error {
	anime := t.IsAnime()
	if t.Type == core.TypeEpisode && t.ShowKey != 0 {
		if show, err := s.d.Catalog.CachedTitle(ctx, t.ShowKey); err == nil && show != nil {
			anime = anime || show.IsAnime()
			t.ShowIDs = show.IDs
			if t.ShowTitle == "" {
				t.ShowTitle = show.Title
			}
			t.ShowOriginalTitle = show.OriginalTitle
			t.ShowYear = show.Year
			if t.ShowEpisodeCount == 0 {
				t.ShowEpisodeCount = show.LeafCount
			}
			if t.Language == "" {
				t.Language = show.Language
			}
		}
	}
	req := core.SearchRequest{
		Type:              t.Type,
		IDs:               t.IDs,
		Title:             t.Title,
		OriginalTitle:     t.OriginalTitle,
		Year:              t.Year,
		AlternativeTitles: t.AlternativeTitles,
		Released:          t.Released,
		Anime:             anime,
	}
	if t.Type == core.TypeEpisode {
		req.IDs = t.ShowIDs
		req.EpisodeSource = t.EpisodeOrder.Source
		req.Released = cmp.Or(t.EpisodeAirDate, t.Released)
		req.Title = cmp.Or(t.ShowTitle, t.Title)
		req.OriginalTitle = t.ShowOriginalTitle
		req.Year = cmp.Or(t.ShowYear, t.Year)
		req.Season = t.Season
		req.Episode = t.Episode
		req.EpisodeTitle = t.Title
		req.AbsoluteEpisode = t.AbsoluteEpisode
		req.ShowEpisodeCount = t.ShowEpisodeCount
	}

	sources := input.sources
	ids := input.availability.IndexerIDs
	policy := input.policy
	quality := ""
	asked, denied, failed := 0, 0, 0
	// Search-only installs have no incoming feed to discover a late upload.
	// Let fresh episodes go first and spend the existing budget on retries.
	var episodeRetry int64
	if t.Type == core.TypeEpisode && windowEndTS == 0 && !input.hasRecentFeed(t.Type, anime) {
		now := s.now()
		interval := time.Hour
		if now.Sub(time.Unix(anchorTS, 0)) >= 48*time.Hour {
			interval = 24 * time.Hour
		}
		episodeRetry = now.Add(interval).Unix()
	}

	targets := sources.searchTargets(ids, t.Type, anime)
	// Spread first looks across eligible sources. Fetch at most one
	// targeted search per attempt.
	slot := uint64(max(0, (s.now().Unix()-anchorTS)/3600)) + uint64(t.Key)
	if len(targets) > 1 {
		first := int(slot % uint64(len(targets)))
		targets = targets[first : first+1]
	}
	for _, f := range targets {
		var skip map[string]bool
		if len(sources.all) > 0 {
			skip = make(map[string]bool, len(sources.all))
			for _, other := range sources.all {
				if other.ID != f.ID {
					skip[other.ID] = true
				}
			}
		}
		opCtx, op := s.startSpending(ctx, "search", f.Name)
		bctx, cancel := context.WithTimeout(core.WithUnattendedSearch(core.WithIndexerSkip(s.budgetContext(opCtx, titleSearch), skip)), probeSourceTimeout)
		releases, err := s.d.Search(bctx, req)
		cancel()
		s.finishSpending(ctx, op, []spendingAnswer{{target: spendingTarget{title: t}, result: searchSpendingResult(releases, err)}})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && len(releases) == 0 {
			if errors.Is(err, core.ErrBudgetExhausted) || errors.Is(err, context.Canceled) {
				denied++
			} else {
				failed++
			}
			continue
		}
		asked++
		type retainedCandidate struct {
			rel          core.Release
			source       core.ReleaseFeed
			revision     int64
			physicalOnly bool
		}
		var retained []retainedCandidate
		for _, r := range releases {
			if r.Info.Title == "" && r.Name != "" {
				r.Info = releaseparse.Parse(r.Name)
			}
			accepted, reason, e := s.d.Validator.FeedCandidate(ctx, &t, r)
			if e != nil {
				return e
			}
			physicalOnly := reason != ""
			if physicalOnly {
				if quality == "" {
					quality = reason
				}
				if r.ID == "" || r.Protocol != core.ProtocolTorrent || r.InfoHash == "" || !input.usable(core.ProtocolTorrent) {
					continue
				}
				accepted = r
			}
			src := sources.origin(accepted)
			if src.ID == "" {
				if !sources.canUseProbeOrigin(accepted) {
					continue
				}
				src = core.ReleaseFeed{ID: "probe", Name: accepted.Indexer, Generation: "probe", Protocol: accepted.Protocol, Supported: true}
			}
			revision, e := s.rememberRevision(ctx, src, t, accepted, policy)
			if e != nil {
				return e
			}
			retained = append(retained, retainedCandidate{accepted, src, revision, physicalOnly})
		}
		verifiedHashes, definitiveCache := s.probeTorrentCache(ctx, t, releases)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		foundCandidate := false
		for _, candidate := range retained {
			accepted, src, revision := candidate.rel, candidate.source, candidate.revision
			if candidate.physicalOnly {
				result := "unavailable"
				if verifiedHashes[strings.ToLower(accepted.InfoHash)] {
					result = "verified"
				} else if !definitiveCache {
					continue
				}
				if _, err := s.db.ExecContext(ctx, `UPDATE availability_releases SET check_at=?,check_result=?,check_scope=?
 WHERE id=? AND rating_key=? AND source_id=? AND generation=? AND revision=? AND state<>'verified'`,
					s.now().Unix(), result, input.checkScopes.torrent, accepted.ID, t.Key, src.ID, src.Generation, revision); err != nil {
					return err
				}
				continue
			}
			foundCandidate = true
			if accepted.Protocol == core.ProtocolTorrent && accepted.InfoHash != "" && input.usable(core.ProtocolTorrent) {
				if verifiedHashes[accepted.InfoHash] || verifiedHashes[strings.ToLower(accepted.InfoHash)] {
					s.recordVerifiedRelease(ctx, src, t, accepted, revision, policy, "Cached by a configured debrid provider", 1, input.gatePolicy, input.checkScopes.torrent)
				} else if definitiveCache {
					res, err := s.db.ExecContext(ctx, `UPDATE availability_releases SET state='unavailable',reason='Not cached by the configured debrid providers',verified_at=0,check_at=?,check_result='unavailable',check_scope=?,policy=?,next_check=? WHERE id=? AND rating_key=? AND source_id=? AND generation=? AND revision=? AND state<>'verified'`,
						s.now().Unix(), input.checkScopes.torrent, policy, s.now().Unix()+3600, accepted.ID, t.Key, src.ID, src.Generation, revision)
					if err != nil {
						return err
					}
					if n, _ := res.RowsAffected(); n > 0 {
						s.publishConsoleEvidence(ctx, t.Key, accepted, src.ID, policy, 0)
					}
				}
			}
			if s.isGateOpen(ctx, input.gatePolicy, t.Key) {
				return s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, "found", "", 0, basePrio)
			}
		}
		if foundCandidate && episodeRetry == 0 {
			return s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, "none", "", 0, basePrio)
		}
	}
	if episodeRetry != 0 && asked > 0 {
		return s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, "retry", quality, episodeRetry, 0)
	}
	if asked == 0 && (denied > 0 || failed > 0) {
		nextAt := int64(0)
		state := "none"
		if !retry || episodeRetry != 0 {
			now := s.now()
			next := now.Add(15 * time.Minute)
			if denied > 0 {
				next = now.UTC().Truncate(24 * time.Hour).Add(24*time.Hour + time.Duration(uint64(t.Key)*2654435761%3600)*time.Second)
			}
			if windowEndTS == 0 || next.Unix() < windowEndTS {
				nextAt, state = next.Unix(), "retry"
			}
		}
		if err := s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, state, "Search could not be completed", nextAt, basePrio); err != nil {
			return err
		}
		return nil
	}
	if quality != "" {
		return s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, "quality", quality, 0, basePrio)
	}
	return s.saveTitleCheckDue(ctx, input.gatePolicy, t.Key, lease, anchorTS, "none", "", 0, basePrio)
}

func (s *Service) probeTorrentCache(ctx context.Context, title core.Title, rs []core.Release) (map[string]bool, bool) {
	if s.d.CacheCheck == nil {
		return nil, false
	}
	var hashes []string
	for _, r := range rs {
		if r.Protocol == core.ProtocolTorrent && r.InfoHash != "" {
			hashes = append(hashes, r.InfoHash)
		}
	}
	if len(hashes) == 0 {
		return nil, false
	}
	opCtx, op := s.startSpending(ctx, "cache", "")
	bctx, cancel := context.WithTimeout(s.budgetContext(opCtx, verifyCheck), 15*time.Second)
	cached, definitive := s.d.CacheCheck(bctx, hashes)
	cancel()
	verified := map[string]bool{}
	for h, ok := range cached {
		if ok {
			verified[h] = true
			verified[strings.ToLower(h)] = true
		}
	}
	var answers []spendingAnswer
	for _, r := range rs {
		if r.Protocol != core.ProtocolTorrent || r.InfoHash == "" {
			continue
		}
		result := cacheSpendingResult(verified[strings.ToLower(r.InfoHash)], definitive)
		answers = append(answers, spendingAnswer{target: spendingTarget{title: title, releaseName: r.Name}, result: result})
	}
	s.finishSpending(ctx, op, answers)
	return verified, definitive
}

// titleCheck is a title's last probe: when, what it found, and when the next
// scheduled retry runs (zero: nothing pending).
type titleCheck struct {
	checked, next time.Time
	state, reason string
}

func (s *Service) titleCheck(ctx context.Context, key core.RatingKey) (titleCheck, error) {
	return s.readTitleCheck(ctx, key, s.snapshotFor(ctx).gatePolicy)
}

func (s *Service) readTitleCheck(ctx context.Context, key core.RatingKey, gatePolicy string) (titleCheck, error) {
	var checked, next int64
	var c titleCheck
	err := s.db.QueryRowContext(ctx, `SELECT checked_at,next_check,state,reason FROM availability_title_checks WHERE rating_key=? AND gate_policy=?`, int64(key), gatePolicy).Scan(&checked, &next, &c.state, &c.reason)
	if errors.Is(err, sql.ErrNoRows) {
		return titleCheck{}, nil
	}
	if err != nil {
		return titleCheck{}, err
	}
	if checked > 0 {
		c.checked = time.Unix(checked, 0)
	}
	if next > 0 {
		c.next = time.Unix(next, 0)
	}
	return c, nil
}

func (s *Service) saveTitleCheckDue(ctx context.Context, gp string, key core.RatingKey, lease, anchor int64, state, reason string, nextAt int64, priority float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE availability_title_checks SET checked_at=?,next_check=?,state=?,reason=?,priority=?
 WHERE rating_key=? AND gate_policy=? AND next_check=? AND anchor_ts=? AND state<>'found'
 AND NOT EXISTS (SELECT 1 FROM availability_gate WHERE policy=? AND rating_key=? AND closed=0)`,
		s.now().Unix(), nextAt, state, reason, priority, int64(key), gp, lease, anchor, gp, int64(key))
	return err
}

func catalogHomeReleaseAdmission(earliest time.Time, offsetDays int) time.Time {
	if earliest.IsZero() || offsetDays == 0 {
		return earliest
	}
	return earliest.Add(time.Duration(offsetDays) * 24 * time.Hour)
}

func (s *Service) acceptDigitalReleases(ctx context.Context, keys []core.RatingKey, now time.Time, offsetDays int, acceptable map[core.RatingKey]bool) {
	h, ok := s.d.Catalog.(interface {
		HomeReleases(context.Context, []core.RatingKey) (map[core.RatingKey]time.Time, error)
	})
	if !ok {
		return
	}
	got, err := h.HomeReleases(ctx, keys)
	if err != nil {
		return
	}
	for k, at := range got {
		if !at.IsZero() && !catalogHomeReleaseAdmission(at, offsetDays).After(now) {
			acceptable[k] = true
		}
	}
}

// WatchlistEvidence shares the release monitor's first look across viewers and
// watchlist providers. Later watchlist passes read the gate locally.
func (s *Service) WatchlistEvidence(ctx context.Context, title *core.Title) (ready, handled bool, err error) {
	cfg := s.cfg().Availability
	kind := hiddenMovies
	if title.Type == core.TypeEpisode {
		kind = hiddenShows
	}
	if !cfg.Monitor || cfg.ModeFor(kind) != config.ModePlayable || s.d.Search == nil || !s.hasGateTable {
		return false, false, nil
	}
	gp := s.currentGatePolicy()
	if s.visibleGateKeys(ctx, gp, []core.RatingKey{title.Key})[title.Key] {
		return true, true, nil
	}
	now := s.now()
	if !title.IsReleased(now) {
		return false, true, nil
	}
	anchor := cmp.Or(title.EpisodeAirDate, title.Released)
	res, err := s.db.ExecContext(ctx, `INSERT INTO availability_title_checks(rating_key,kind,next_check,anchor_ts,priority,gate_policy)
 SELECT ?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM availability_gate WHERE policy=? AND rating_key=? AND closed=0)
 ON CONFLICT(rating_key) DO UPDATE SET kind=excluded.kind,next_check=excluded.next_check,anchor_ts=excluded.anchor_ts,
 priority=excluded.priority,gate_policy=excluded.gate_policy,state='',reason='',checked_at=0,window_end_ts=0
 WHERE availability_title_checks.gate_policy<>excluded.gate_policy`, int64(title.Key), string(title.Type), max(now.Unix(), anchor.Unix()),
		anchor.Unix(), firstLookPriorityBoost+1000+title.Popularity, gp, gp, int64(title.Key))
	if err != nil {
		return false, true, err
	}
	if inserted, err := res.RowsAffected(); err == nil && inserted > 0 {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return false, true, nil
}
