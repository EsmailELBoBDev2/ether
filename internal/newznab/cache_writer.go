package newznab

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debuggate"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/lru"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/vault"
)

const (
	searchCacheRowLimit     = 128 << 10
	searchCacheDecodedLimit = 8 << 20
	searchCacheQueueLimit   = 16
	searchCacheBatchSize    = 4
)

type searchCacheWrite struct {
	client            *Client
	cfg               config.Indexer
	key               string
	results           []core.Release
	private           []string
	expires           time.Time
	indexer, identity string
}

// A manager owns one lazy writer for all of its indexers. A newer answer
// replaces a queued answer for the same key. The hot cache also keeps answers
// when the persistence queue is full or its transaction fails.
type searchCacheWriter struct {
	db       *sql.DB
	mu       sync.Mutex
	pending  map[string]*searchCacheWrite
	hot      *lru.Cache[string, *searchCacheWrite]
	nzbs     map[string]nzbCacheWrite
	nzbBytes int
	idle     chan struct{}
	closed   bool
}

func (w *searchCacheWriter) put(job *searchCacheWrite) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	if w.hot == nil {
		w.hot = lru.New(lru.Options[string, *searchCacheWrite]{
			MaxEntries: 64, MaxCost: 32 << 20,
			Cost: func(_ string, job *searchCacheWrite) int64 {
				cost := 256 + len(job.private)*64 + len(job.results)*1024
				for _, r := range job.results {
					cost += len(r.Name) + len(r.GUID) + len(r.NZBURL) + len(r.MagnetURL) + len(r.StreamURL)
				}
				return int64(min(cost, 32<<20))
			},
		})
	}
	w.hot.Add(job.key, job)
	if len(w.pending) >= searchCacheQueueLimit && w.pending[job.key] == nil {
		return
	}
	if w.pending == nil {
		w.pending = make(map[string]*searchCacheWrite)
	}
	w.pending[job.key] = job
	pendingSearchWrites.Store(searchWriteKey{w.db, job.key}, job)
	w.startLocked()
}

func (w *searchCacheWriter) startLocked() {
	if w.idle == nil {
		w.idle = make(chan struct{})
		go w.run(context.Background())
	}
}

type nzbCacheWrite struct {
	client *Client
	rel    core.Release
	body   []byte
}

func (c *Client) nzbCacheKey(r core.Release) string {
	return c.indexerID() + "|" + searchIdentity(c.Config()) + "|" + nzbFlightKey(r)
}

func (c *Client) keepPlaybackNZB(ctx context.Context, r core.Release, body []byte) error {
	// Plugin references and PostgreSQL's cross-node grab lock require the
	// descriptor to be durable before the flight releases it.
	if c.cacheWriter == nil || !playbackAccounting(ctx) || isPluginSearchNZB(r) || store.DialectOf(c.db) == store.Postgres {
		return c.keepNZB(ctx, r, body)
	}
	if c.vault == nil {
		return vault.ErrPayloadMissing
	}
	w := c.cacheWriter
	key := c.nzbCacheKey(r)
	copyBody := bytes.Clone(body)
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed && len(w.nzbs) < 8 && w.nzbBytes+len(body) <= 64<<20 && w.nzbs[key].body == nil {
		if w.nzbs == nil {
			w.nzbs = make(map[string]nzbCacheWrite)
		}
		w.nzbs[key] = nzbCacheWrite{client: c, rel: r, body: copyBody}
		w.nzbBytes += len(body)
		w.startLocked()
	}
	return nil
}

func (w *searchCacheWriter) pendingNZB(key string) []byte {
	w.mu.Lock()
	body := w.nzbs[key].body
	w.mu.Unlock()
	return bytes.Clone(body)
}

// Managers attached to the same DB pool see outstanding writes during a
// handoff. Entries live here only until their bounded flush finishes.
type searchWriteKey struct {
	db  *sql.DB
	key string
}

var pendingSearchWrites sync.Map

func (w *searchCacheWriter) lookup(key string, now time.Time) *searchCacheWrite {
	if value, ok := pendingSearchWrites.Load(searchWriteKey{w.db, key}); ok {
		if job := value.(*searchCacheWrite); now.Before(job.expires) {
			return job
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hot != nil {
		if job, ok := w.hot.Get(key); ok && now.Before(job.expires) {
			return job
		}
	}
	return nil
}

func (w *searchCacheWriter) recentSearches(now time.Time, indexer string, limit int) []*searchCacheWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	var jobs []*searchCacheWrite
	if w.hot != nil {
		for _, job := range w.hot.All() {
			if now.Before(job.expires) && (indexer == "" || job.indexer == indexer) {
				jobs = append(jobs, job)
				if len(jobs) == limit {
					break
				}
			}
		}
	}
	return jobs
}

func (w *searchCacheWriter) close() {
	w.mu.Lock()
	w.closed = true
	idle := w.idle
	w.mu.Unlock()
	if idle != nil {
		<-idle
	}
}

func (w *searchCacheWriter) run(ctx context.Context) {
	for {
		w.mu.Lock()
		if len(w.pending) == 0 && len(w.nzbs) == 0 {
			w.pending = nil
			w.nzbs, w.nzbBytes = nil, 0
			close(w.idle)
			w.idle = nil
			w.mu.Unlock()
			return
		}
		batch := make([]*searchCacheWrite, 0, searchCacheBatchSize)
		for _, job := range w.pending {
			batch = append(batch, job)
			if len(batch) == searchCacheBatchSize {
				break
			}
		}
		var nzbKey string
		var nzbWrite nzbCacheWrite
		for nzbKey, nzbWrite = range w.nzbs {
			break
		}
		w.mu.Unlock()

		w.flush(ctx, batch)
		if nzbKey != "" && ctx.Err() == nil {
			// Preserve the original indexer binding across reload.
			if nzbKey == nzbWrite.client.nzbCacheKey(nzbWrite.rel) {
				nzbWrite.client.persistPlaybackNZB(ctx, nzbWrite.rel, nzbWrite.body)
			}
		}

		w.mu.Lock()
		if nzbKey != "" {
			delete(w.nzbs, nzbKey)
			w.nzbBytes -= len(nzbWrite.body)
		}
		for _, job := range batch {
			pendingSearchWrites.CompareAndDelete(searchWriteKey{w.db, job.key}, job)
			if w.pending[job.key] == job {
				delete(w.pending, job.key)
			}
		}
		w.mu.Unlock()
	}
}

func (w *searchCacheWriter) flush(ctx context.Context, batch []*searchCacheWrite) {
	var values []string
	var args []any
	for _, job := range batch {
		if ctx.Err() != nil || !job.client.now().Before(job.expires) {
			continue
		}
		raw, ok := encodeCached(job.cfg, job.results, job.private)
		if !ok {
			continue
		}
		packed := store.PackJSONText(raw, searchCacheRowLimit, searchCacheDecodedLimit)
		if packed == "" {
			continue // An incomplete cache hit could hide a playable release.
		}
		values = append(values, "(?,?,?,?)")
		args = append(args, job.key, indexerIDFor(job.cfg), packed, job.expires.Unix())
	}
	if len(values) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	done, err := store.BackgroundWrite(ctx, w.db)
	if err != nil {
		return
	}
	defer done()
	_, err = w.db.ExecContext(ctx, `INSERT INTO newznab_cache(cache_key,indexer_id,results,expires_at) VALUES `+strings.Join(values, ",")+
		` ON CONFLICT(cache_key) DO UPDATE SET results=excluded.results, expires_at=excluded.expires_at`, args...)
	if log := batch[0].client.log; err != nil && debuggate.Enabled(ctx, log) {
		log.Debug("newznab cache save failed", "outcome", logredact.ErrorKind(err))
	}
}

func init() {
	store.Register("newznab", 14, "SELECT 1;")
	store.RegisterApply("newznab", 14, compactStoredSearchCache)
}

func compactStoredSearchCache(ctx context.Context, tx *sql.Tx) error {
	var after string
	for {
		var key, raw string
		err := tx.QueryRowContext(ctx, `SELECT cache_key, results FROM newznab_cache
			WHERE cache_key>? AND octet_length(results)>? ORDER BY cache_key LIMIT 1`, after, searchCacheRowLimit).Scan(&key, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		after = key
		var packed string
		// Never repack a legacy bare array that may contain credentials.
		if strings.HasPrefix(raw, "{") {
			packed = store.PackJSONText([]byte(raw), searchCacheRowLimit, searchCacheDecodedLimit)
		}
		if packed == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM newznab_cache WHERE cache_key=?`, key)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE newznab_cache SET results=? WHERE cache_key=?`, packed, key)
		}
		if err != nil {
			return err
		}
	}
}

// Cache serialization owns a copy of the search result list. Drop all
// non-serialized bulk data before handing the snapshot to the worker.
func searchCacheSnapshot(results []core.Release) []core.Release {
	results = slices.Clone(results)
	for i := range results {
		r := &results[i]
		r.Fallbacks, r.TorrentFiles = nil, nil
		r.UseTorrentSource(nil)
		r.Info.Seasons = slices.Clone(r.Info.Seasons)
		r.Info.Episodes = slices.Clone(r.Info.Episodes)
		r.Info.AbsoluteEpisodes = slices.Clone(r.Info.AbsoluteEpisodes)
		r.Info.Languages = slices.Clone(r.Info.Languages)
		r.Info.SubtitleLanguages = slices.Clone(r.Info.SubtitleLanguages)
		r.StreamHeaders = maps.Clone(r.StreamHeaders)
		r.AddonSubtitles = slices.Clone(r.AddonSubtitles)
		r.IndexerSubtitles = slices.Clone(r.IndexerSubtitles)
		r.DebridCached = slices.Clone(r.DebridCached)
		r.DebridUncached = slices.Clone(r.DebridUncached)
	}
	return results
}

func cacheableSearch(results []core.Release) bool {
	for _, r := range results {
		if r.Private && r.TorrentSource() != nil {
			return false
		}
		for _, link := range releaseLinks(&r) {
			if strings.ContainsRune(*link, 0) {
				return false
			}
		}
		for _, value := range r.StreamHeaders {
			if strings.ContainsRune(value, 0) {
				return false
			}
		}
	}
	return true
}
