package catalog

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

// Only positive TMDB classifications are stored. Older servers ignore the
// extra catalog_meta keys and continue to use catalog_titles.adult. Keeping
// the effective value there also keeps browse, ranks and counts in step.
type tmdbMark struct {
	raw    string
	hidden bool
}

func (c *Catalog) mark(key core.RatingKey) tmdbMark {
	v, _ := c.marks.Load(key)
	m, _ := v.(tmdbMark)
	return m
}

// A mark waits in memory until a batch that stores the title, or the queue
// behind the answer, writes it.
type unwrittenMark struct {
	raw   string
	stale bool // a stored row still shows the title otherwise than the mark says
}

type keepingKey struct{}

// Keeping is the context of somebody bringing in a title they keep: matching a
// file of their own, a Radarr or Sonarr import, or adding it by hand. The
// switch hides no title from them; porn stays refused.
func Keeping(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepingKey{}, true)
}

// hiddenFrom is hiddenTitle for the caller of ctx.
func (c *Catalog) hiddenFrom(ctx context.Context, t *core.Title) bool {
	if !c.hiddenTitle(t) {
		return false
	}
	return t == nil || ctx.Value(keepingKey{}) == nil || c.mark(markKey(t)).raw != "softcore"
}

// Refused is whether the title is left out for the caller of ctx.
func (c *Catalog) Refused(ctx context.Context, t *core.Title) bool { return c.hiddenFrom(ctx, t) }

func markKey(t *core.Title) core.RatingKey {
	if t.ShowKey != 0 {
		return t.ShowKey
	}
	return t.Key
}

// Cached cards can outlive a switch change.
func (c *Catalog) hiddenTitle(t *core.Title) bool {
	return t == nil || t.Adult || c.mark(markKey(t)).hidden
}

func (c *Catalog) IncludeErotic() bool { return c.config().IncludeAdult }

// keptSQL is whether somebody keeps the title of catalog_titles AS t: added by
// hand, or held as a file of their own or a Radarr or Sonarr download. Such a
// title stays visible with the switch off, under the usual age limits.
func (c *Catalog) keptSQL() string {
	return "(t.manual_type<>'' OR t.attached_source<>0 OR EXISTS " + c.arrDownloadMatchSQL("") + " OR " + localLibraryMatchSQL("") +
		" OR EXISTS (SELECT 1 FROM libraries_catalogue_members m WHERE m.key=t.key AND m.source_id LIKE 'manual:%')" +
		" OR EXISTS (SELECT 1 FROM catalog_manual_sources s JOIN catalog_titles a ON a.key=s.key WHERE a.show_key=t.key))"
}

func (c *Catalog) classify(raw string, owned bool) tmdbMark {
	return tmdbMark{raw, raw == "adult" || raw == "softcore" && !owned && !c.IncludeErotic()}
}

// TMDBHidden records what TMDB says of a title and answers whether it is
// hidden. It reads, and never writes: the answer does not wait for a writer.
// A missing field in an older cached response keeps a known classification.
func (c *Catalog) TMDBHidden(ctx context.Context, key core.RatingKey, adult bool, soft *bool) bool {
	old := c.mark(key)
	raw := ""
	switch {
	case adult:
		raw = "adult"
	case soft == nil:
		return old.hidden
	case *soft:
		raw = "softcore"
	}
	if old.raw == raw {
		return old.hidden
	}
	var shown sql.NullBool // the stored row's, where there is one
	if err := c.db.QueryRowContext(ctx, `SELECT adult FROM catalog_titles WHERE key=?`, key).Scan(&shown); err != nil && !errors.Is(err, sql.ErrNoRows) {
		c.log.Debug("catalog: read TMDB classification", "err", err)
	}
	m := c.classify(raw, c.isOwnerIncluded(key))
	if m.hidden && raw == "softcore" && shown.Valid {
		var kept bool
		if err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_titles t WHERE t.key=? AND `+c.keptSQL()+`)`, key).Scan(&kept); err != nil {
			c.log.Debug("catalog: read who keeps a title", "err", err)
		}
		m = c.classify(raw, kept)
	}
	c.unwrittenMu.Lock()
	if c.unwritten == nil {
		c.unwritten = map[core.RatingKey]unwrittenMark{}
	}
	c.unwritten[key] = unwrittenMark{raw: raw, stale: c.unwritten[key].stale || shown.Valid && shown.Bool != m.hidden}
	c.marks.Store(key, m)
	c.unwrittenMu.Unlock()
	c.queueMarks()
	return m.hidden
}

// tmdbRefused is whether a search answer leaves the title out for the caller of
// ctx: for somebody bringing in a title they keep, porn only.
func (c *Catalog) tmdbRefused(ctx context.Context, key core.RatingKey, adult bool, soft *bool) bool {
	hidden := c.TMDBHidden(ctx, key, adult, soft)
	if ctx.Value(keepingKey{}) != nil {
		return c.mark(key).raw == "adult" || adult
	}
	return hidden
}

// marksDelay lets the batch that stores a title write its mark with it.
const marksDelay = 5 * time.Second

func (c *Catalog) queueMarks() {
	c.unwrittenMu.Lock()
	if c.markWrites == nil {
		c.markWrites = store.NewOutbox(store.OutboxOptions[struct{}, struct{}]{
			SQLiteDB: c.db, Name: "erotic film marks", Logger: c.log,
			FlushInterval: marksDelay, Timeout: 30 * time.Second,
			Apply: func(ctx context.Context, _, _ struct{}) error { return c.flushMarks(ctx) },
		})
	}
	queue := c.markWrites
	c.unwrittenMu.Unlock()
	queue.Enqueue(struct{}{}, struct{}{})
}

func (c *Catalog) flushMarks(ctx context.Context) error {
	c.markMu.Lock()
	defer c.markMu.Unlock()
	return c.flushMarksLocked(ctx)
}

func (c *Catalog) flushMarksLocked(ctx context.Context) error {
	for {
		c.unwrittenMu.Lock()
		keys := make([]core.RatingKey, 0, min(len(c.unwritten), syncWriteBatch))
		for key := range c.unwritten {
			if keys = append(keys, key); len(keys) == syncWriteBatch {
				break
			}
		}
		c.unwrittenMu.Unlock()
		if len(keys) == 0 {
			return nil
		}
		var committed func()
		if err := c.runWriteChunk(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
			committed, err = c.storeMarks(ctx, tx, keys)
			return err
		}); err != nil {
			return err
		}
		committed()
	}
}

// storeMarks writes the marks of these titles that are new, and shows the ones
// somebody now keeps, in tx. A batch calls it once its rows are stored. The
// function it answers runs after the commit: it drops cached lists once, and
// only if a stored row changed what it shows.
func (c *Catalog) storeMarks(ctx context.Context, tx *sql.Tx, keys []core.RatingKey) (func(), error) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	written := map[core.RatingKey]tmdbMark{}
	changed, notify := false, false
	for _, key := range slices.Compact(keys) {
		c.unwrittenMu.Lock()
		pending, unwritten := c.unwritten[key]
		c.unwrittenMu.Unlock()
		m := c.mark(key)
		if !unwritten && !(m.raw == "softcore" && m.hidden) {
			continue
		}
		if m.raw == "softcore" {
			var kept bool
			if !c.IncludeErotic() {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_titles t WHERE t.key=? AND `+c.keptSQL()+`)`, key).Scan(&kept); err != nil {
					return nil, err
				}
			}
			m = c.classify(m.raw, kept || c.isOwnerIncluded(key))
		}
		if unwritten {
			id := "tmdb-mark/" + strconv.FormatInt(int64(key), 10)
			var err error
			if m.raw == "" {
				_, err = tx.ExecContext(ctx, "DELETE FROM catalog_meta WHERE k=?", id)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO catalog_meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, id, m.raw)
			}
			if err != nil {
				return nil, err
			}
		}
		rows, err := writeHidden(ctx, tx, key, m.hidden)
		if err != nil {
			return nil, err
		}
		written[key] = m
		changed = changed || rows > 0 || pending.stale
		notify = notify || unwritten
	}
	return func() {
		if len(written) == 0 {
			return
		}
		c.unwrittenMu.Lock()
		for key, m := range written {
			if pending, ok := c.unwritten[key]; ok && pending.raw != m.raw {
				continue // TMDB has said otherwise since
			}
			delete(c.unwritten, key)
			c.marks.Store(key, m)
		}
		c.unwrittenMu.Unlock()
		if changed {
			c.invalidateMarks()
		}
		if notify || changed {
			c.ownerIncludes.RLock()
			iv := c.ownerIncludes.bus
			c.ownerIncludes.RUnlock()
			iv.Notify("tmdb-marks")
		}
	}, nil
}

func itemMarkKeys(items []upsertItem) []core.RatingKey {
	keys := make([]core.RatingKey, len(items))
	for i := range items {
		keys[i] = markKey(&items[i].t)
	}
	return keys
}

// writeHidden answers how many stored rows it changed.
func writeHidden(ctx context.Context, tx *sql.Tx, key core.RatingKey, hidden bool) (int64, error) {
	value := 0
	if hidden {
		value = 1
	}
	res, err := tx.ExecContext(ctx, `UPDATE catalog_titles SET adult=? WHERE key=? AND adult<>?`, value, key, value)
	if err != nil {
		return 0, err
	}
	rows, err := res.RowsAffected()
	if err != nil || key.Kind() != core.KindShow {
		return rows, err
	}
	res, err = tx.ExecContext(ctx, `UPDATE catalog_titles SET adult=? WHERE show_key=? AND adult<>?`, value, key, value)
	if err != nil {
		return 0, err
	}
	children, err := res.RowsAffected()
	return rows + children, err
}

// A queued summary or child write can cross a change of the setting.
func (c *Catalog) applyMark(t *core.Title, o *upsertOpts) {
	key := t.Key
	if t.ShowKey != 0 {
		key = t.ShowKey
	}
	if m := c.mark(key); m.raw != "" {
		o.softcore = m.raw == "softcore"
		t.Adult = m.hidden && !(o.softcore && t.ManualType != "")
	}
}

func (c *Catalog) invalidateMarks() {
	c.cacheMu.Lock()
	clear(c.titleCache)
	c.cacheMu.Unlock()
	c.writeGen.Add(1)
	c.clearTitleLists()
}

func (c *Catalog) refreshMarks() {
	if err := c.reloadMarks(context.Background()); err != nil {
		c.log.Error("catalog: update TMDB visibility", "err", err)
	}
}

// readMarks reads the sparse marks, with a primary-key lookup for the mirrored
// title, and which rows they change. Where no title has a mark there is nothing
// to ask about who keeps what.
func (c *Catalog) readMarks(ctx context.Context) (map[core.RatingKey]tmdbMark, []core.RatingKey, error) {
	marks := map[core.RatingKey]tmdbMark{}
	var marked bool
	if err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM catalog_meta WHERE k LIKE 'tmdb-mark/%')`).Scan(&marked); err != nil || !marked {
		return marks, nil, err
	}
	rows, err := c.db.QueryContext(ctx, `SELECT m.id,m.v,t.adult,COALESCE(`+c.keptSQL()+`,FALSE)
 FROM (SELECT CAST(substr(k,11) AS BIGINT) id,v FROM catalog_meta WHERE k LIKE 'tmdb-mark/%') m
 LEFT JOIN catalog_titles t ON t.key=m.id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var changes []core.RatingKey
	for rows.Next() {
		var key core.RatingKey
		var raw string
		var adult sql.NullBool
		var owned bool
		if err := rows.Scan(&key, &raw, &adult, &owned); err != nil {
			return nil, nil, err
		}
		m := c.classify(raw, owned || c.isOwnerIncluded(key))
		marks[key] = m
		if adult.Valid && adult.Bool != m.hidden {
			changes = append(changes, key)
		}
	}
	return marks, changes, rows.Err()
}

// Only changed rows need writing, including after an offline config change.
func (c *Catalog) reloadMarks(ctx context.Context) error {
	c.markMu.Lock()
	defer c.markMu.Unlock()
	if err := c.flushMarksLocked(ctx); err != nil {
		return err
	}
	marks, changes, err := c.readMarks(ctx)
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		if err := c.runWriteChunk(ctx, func(ctx context.Context, tx *sql.Tx) error {
			for _, k := range changes {
				if _, err := writeHidden(ctx, tx, k, marks[k].hidden); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	visibilityChanged := len(changes) > 0
	// A mark TMDB gave since the flush is newer than the stored one.
	c.unwrittenMu.Lock()
	c.marks.Range(func(k, v any) bool {
		key := k.(core.RatingKey)
		if _, ok := marks[key]; !ok {
			if _, newer := c.unwritten[key]; !newer {
				visibilityChanged = true
				c.marks.Delete(k)
			}
		}
		return true
	})
	for k, m := range marks {
		if _, newer := c.unwritten[k]; !newer {
			visibilityChanged = visibilityChanged || c.mark(k).hidden != m.hidden
			c.marks.Store(k, m)
		}
	}
	c.unwrittenMu.Unlock()
	if visibilityChanged {
		c.invalidateMarks()
	}
	if len(changes) > 0 {
		titles := make([]core.Title, 0, len(changes))
		ids := make([]int64, 0, len(changes))
		for _, k := range changes {
			typ := core.TypeMovie
			if k.Kind() == core.KindShow {
				typ = core.TypeShow
			}
			titles = append(titles, core.Title{Key: k, Type: typ})
			ids = append(ids, int64(k))
		}
		c.noteSearchWrites(ctx, titles)
		// A hidden title has no name in the search file. Restore it immediately
		// when possible. The normal change feed follows if it is being built.
		if f := &c.searchFile; f.mu.TryLock() {
			defer f.mu.Unlock()
			if ix := f.index.Load(); ix != nil {
				return c.applySearchChanges(ctx, ix, ids, ix.State().Applied)
			}
		}
	}
	return nil
}
