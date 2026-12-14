package newznab

import (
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
	"github.com/braedonsaunders/ether/internal/store"
)

const (
	searchCacheRowLimit     = 128 << 10
	searchCacheDecodedLimit = 8 << 20
	searchCacheQueueLimit   = 16
	searchCacheBatchSize    = 4
	searchCacheReleaseLimit = 4096
)

type searchCacheWrite struct {
	client  *Client
	cfg     config.Indexer
	key     string
	results []core.Release
	private []string
	expires time.Time
	raw     string // set by the worker under mu, after redaction and compression
}

// A manager owns one lazy writer for all of its indexers. A newer answer
// replaces a queued answer for the same key. A full queue drops cache fills.
type searchCacheWriter struct {
	db      *sql.DB
	mu      sync.Mutex
	pending map[string]*searchCacheWrite
	idle    chan struct{}
	cancel  context.CancelFunc
	closed  bool
}

func (w *searchCacheWriter) put(job *searchCacheWrite) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || (len(w.pending) >= searchCacheQueueLimit && w.pending[job.key] == nil) {
		return
	}
	if w.pending == nil {
		w.pending = make(map[string]*searchCacheWrite)
	}
	w.pending[job.key] = job
	if w.idle == nil {
		ctx, cancel := context.WithCancel(context.Background())
		w.cancel = cancel
		w.idle = make(chan struct{})
		go w.run(ctx)
	}
}

func (w *searchCacheWriter) ready(key string, now time.Time) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if job := w.pending[key]; job != nil && now.Before(job.expires) {
		return job.raw
	}
	return ""
}

func (w *searchCacheWriter) close() {
	w.mu.Lock()
	w.closed = true
	if w.cancel != nil {
		w.cancel()
	}
	idle := w.idle
	w.mu.Unlock()
	if idle != nil {
		<-idle
	}
}

func (w *searchCacheWriter) run(ctx context.Context) {
	for {
		w.mu.Lock()
		if w.closed || len(w.pending) == 0 {
			w.pending = nil
			w.cancel()
			close(w.idle)
			w.idle, w.cancel = nil, nil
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
		w.mu.Unlock()

		w.flush(ctx, batch)

		w.mu.Lock()
		for _, job := range batch {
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
		w.mu.Lock()
		job.raw = packed
		w.mu.Unlock()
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
	for i := range results {
		r := &results[i]
		r.Fallbacks, r.TorrentFiles = nil, nil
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
