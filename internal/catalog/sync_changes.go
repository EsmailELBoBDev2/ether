package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debuggate"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/tmdb"
)

// TMDB's /movie/changes and /tv/changes list the ids edited in a date
// range of at most 14 days. The sync refreshes the stored titles among
// them, and only those: a title TMDB did not edit is never refetched or
// rewritten for its metadata. A title with full details gets a full
// detail fetch; a summary row gets the lean fetch. Both write through
// upsertMany, which writes nothing when nothing changed.

// changesSource is the /changes endpoint (*tmdb.Client).
type changesSource interface {
	Changes(ctx context.Context, tv bool, start, end time.Time, page int) (*tmdb.Paged[tmdb.ChangedID], error)
}

// changesMaxPages bounds one window's paging (TMDB lists about 8,000
// movie ids a day, 100 a page).
const changesMaxPages = 1000

// syncChanges refreshes stored titles TMDB changed since the last pass.
// The first pass only records today: the mirror was just filled.
func (c *Catalog) syncChanges(ctx context.Context) error {
	src, ok := c.tmdb().(changesSource)
	if !ok || !c.TMDBConfigured() {
		return nil
	}
	today := c.now().UTC().Truncate(24 * time.Hour)
	demand := c.tmdbDemand()
	// Progress is kept per type: a type with no library stops advancing, so
	// when a library brings it back the feed resumes from where it stopped
	// and the edits made meanwhile are read.
	var syncErr error
	for _, tv := range []bool{false, true} {
		if !demand.of(tv) {
			continue
		}
		syncErr = errors.Join(syncErr, c.syncChangesType(ctx, src, tv, today))
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(syncErr, ctx.Err())
}

// changesKey is the meta key holding one type's change-feed progress.
func changesKey(tv bool) string { return "changes_since_" + demandKey(tv) }

func changesStateKey(tv bool) string { return "changes_state_" + demandKey(tv) }

type changesState struct {
	Deferred []int64 `json:"deferred,omitempty"`
}

func (c *Catalog) syncChangesType(ctx context.Context, src changesSource, tv bool, today time.Time) error {
	var state changesState
	var raw string
	err := c.db.QueryRowContext(ctx, `SELECT v FROM catalog_meta WHERE k=?`, changesStateKey(tv)).Scan(&raw)
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return fmt.Errorf("catalog: read TMDB changes state: %w", err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	since, err := c.changesSince(ctx, tv)
	if err != nil {
		return err
	}
	c.setProgress(func(p *SyncProgress) { p.Phase = "changes" })
	var ids []int64
	var feedErr error
	if !since.IsZero() && !since.After(today) {
		ids, feedErr = c.changedIDs(ctx, src, tv, since, today)
	}
	// Retry older failures even if the feed fails. Check each ID only once
	// when it also reappears in the current feed window.
	seen := make(map[int64]bool, len(ids)+len(state.Deferred))
	work := make([]int64, 0, len(ids)+len(state.Deferred))
	for _, list := range [][]int64{state.Deferred, ids} {
		for _, id := range list {
			if !seen[id] {
				seen[id] = true
				work = append(work, id)
			}
		}
	}
	result, refreshErr := c.refreshChanged(ctx, tv, work)
	state.Deferred = state.Deferred[:0]
	for _, id := range work {
		if result[id] == refreshDeferred {
			state.Deferred = append(state.Deferred, id)
		}
	}
	rawState, err := json.Marshal(state)
	if err != nil {
		return err
	}
	var saveErr error
	if feedErr == nil {
		// Commit the day and outstanding work together. Read the start day
		// again next time to pick up edits made later that day.
		_, saveErr = c.db.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES (?,?), (?,?)
			ON CONFLICT(k) DO UPDATE SET v=excluded.v`, changesStateKey(tv), string(rawState), changesKey(tv), today.Format(time.DateOnly))
	} else {
		saveErr = c.setMeta(ctx, changesStateKey(tv), string(rawState))
	}
	if len(state.Deferred) != 0 {
		c.log.Warn("catalog: TMDB changes deferred", "tv", tv, "count", len(state.Deferred))
	}
	return errors.Join(feedErr, refreshErr, saveErr)
}

// A type with no progress of its own inherits the day older versions shared.
func (c *Catalog) changesSince(ctx context.Context, tv bool) (time.Time, error) {
	for _, key := range []string{changesKey(tv), "changes_since"} {
		var value string
		err := c.db.QueryRowContext(ctx, `SELECT v FROM catalog_meta WHERE k=?`, key).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return time.Time{}, err
		}
		if day, err := time.Parse(time.DateOnly, value); err == nil {
			return day, nil
		}
	}
	return time.Time{}, nil
}

// changedIDs pages /changes over [since, today] in windows of at most 14
// days and returns the distinct ids.
func (c *Catalog) changedIDs(ctx context.Context, src changesSource, tv bool, since, today time.Time) ([]int64, error) {
	seen := map[int64]bool{}
	var ids []int64
	span := int(tmdb.ChangesMaxWindow/(24*time.Hour)) - 1
	for start := since; !start.After(today); start = start.AddDate(0, 0, span+1) {
		end := start.AddDate(0, 0, span)
		if end.After(today) {
			end = today
		}
		for page := 1; page <= changesMaxPages; page++ {
			res, err := src.Changes(ctx, tv, start, end, page)
			if err != nil {
				return nil, fmt.Errorf("catalog: TMDB changes tv=%t %s..%s page %d: %w", tv, start.Format("2006-01-02"), end.Format("2006-01-02"), page, err)
			}
			for _, ch := range res.Results {
				if ch.ID > 0 && !seen[ch.ID] {
					seen[ch.ID] = true
					ids = append(ids, ch.ID)
				}
			}
			if page >= res.TotalPages || len(res.Results) == 0 {
				break
			}
		}
	}
	return ids, nil
}

// refreshChanged refetches the changed ids the mirror holds.
func (c *Catalog) refreshChanged(ctx context.Context, tv bool, ids []int64) (refreshResult, error) {
	if len(ids) == 0 {
		return nil, ctx.Err()
	}
	result := make(refreshResult, len(ids))
	var detailed []int64
	var lean []uint64
	for start := 0; start < len(ids); start += 500 {
		chunk := ids[start:min(start+500, len(ids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = int64(titleKey(tv, id))
			result[id] = refreshRemoved
		}
		rows, err := c.db.QueryContext(ctx, `SELECT key, detail FROM catalog_titles WHERE key IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key int64
			var detail int
			if err := rows.Scan(&key, &detail); err != nil {
				rows.Close()
				return nil, err
			}
			id := core.RatingKey(key).TMDB()
			delete(result, id)
			if detail != 0 {
				detailed = append(detailed, id)
			} else {
				lean = append(lean, packFill(0, id))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	c.log.Info("catalog: TMDB changes", "tv", tv, "changed", len(ids), "stored_detailed", len(detailed), "stored_summary", len(lean))
	summary, err := c.fillByID(core.WithMetadataRefresh(ctx), tv, lean, true)
	for id, outcome := range summary {
		result[id] = outcome
	}
	if err != nil {
		return result, err
	}
	details, err := c.refreshDetails(ctx, tv, detailed)
	for id, outcome := range details {
		result[id] = outcome
	}
	return result, err
}

// refreshDetails refetches full details, fillWorkers at a time. A title
// gone from TMDB keeps its stored row.
func (c *Catalog) refreshDetails(ctx context.Context, tv bool, ids []int64) (refreshResult, error) {
	if len(ids) == 0 || !c.TMDBConfigured() || !c.demanded(tv) {
		return nil, ctx.Err()
	}
	start := debuggate.Start(ctx, c.log)
	parent := ctx
	ctx, cancel := context.WithCancel(core.WithMetadataRefresh(ctx))
	defer cancel()
	jobs := make(chan int64)
	result := make(refreshResult, len(ids))
	var mu sync.Mutex
	var stopErr error
	var failures refreshFailures
	var wg sync.WaitGroup
	for range fillWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if ctx.Err() != nil {
					return
				}
				var err error
				if tv {
					err = c.fetchShowDetails(ctx, id)
				} else {
					err = c.fetchMovieDetails(ctx, id)
				}
				mu.Lock()
				switch {
				case err == nil:
					result[id] = refreshProcessed
				case errors.Is(err, core.ErrNotFound):
					result[id] = refreshRemoved
				case ctx.Err() == nil && failures.stop(err):
					stopErr = fmt.Errorf("catalog: refresh changed details: %w", err)
					cancel()
				}
				mu.Unlock()
			}
		}()
	}
send:
	for _, id := range ids {
		select {
		case jobs <- id:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()
	err := errors.Join(stopErr, parent.Err())
	if !start.IsZero() {
		c.log.DebugContext(ctx, "catalog: detail refresh batch", "tv", tv, "requested", len(ids), "failures", failures.count, "took", time.Since(start), "outcome", logredact.ErrorKind(err))
	}
	return result, err
}
