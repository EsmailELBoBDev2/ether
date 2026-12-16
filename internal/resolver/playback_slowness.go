package resolver

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const slowPlaybackRetention = 7 * 24 * time.Hour

func init() {
	store.Register("resolver", 24, `
CREATE TABLE resolver_slow_playback (
  rating_key BIGINT NOT NULL,
  release_id TEXT NOT NULL,
  source_path TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  PRIMARY KEY (rating_key, release_id, source_path)
);
CREATE INDEX resolver_slow_playback_expires ON resolver_slow_playback(expires_at);`)
}

type slowPlaybackPath struct {
	releaseID string
	source    string
}

type playbackSourceKey struct {
	title core.RatingKey
	slowPlaybackPath
}

func (s *Service) storeSlowPlayback(ctx context.Context, key playbackSourceKey, expires int64) error {
	if s.db == nil {
		s.delivery.mu.Lock()
		defer s.delivery.mu.Unlock()
		if s.delivery.slow == nil {
			s.delivery.slow = make(map[playbackSourceKey]int64)
		}
		if _, exists := s.delivery.slow[key]; !exists {
			now := s.now().Unix()
			boundMap(s.delivery.slow, 256, func(expiry int64) bool { return expiry <= now })
		}
		s.delivery.slow[key] = max(s.delivery.slow[key], expires)
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO resolver_slow_playback (rating_key, release_id, source_path, expires_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (rating_key, release_id, source_path) DO UPDATE SET expires_at=excluded.expires_at
WHERE resolver_slow_playback.expires_at < excluded.expires_at`, int64(key.title), key.releaseID, key.source, expires)
	return err
}

func (s *Service) clearSlowPlayback(ctx context.Context, key playbackSourceKey) error {
	if s.db == nil {
		s.delivery.mu.Lock()
		delete(s.delivery.slow, key)
		s.delivery.mu.Unlock()
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM resolver_slow_playback WHERE rating_key=? AND release_id=? AND source_path=?`,
		int64(key.title), key.releaseID, key.source)
	return err
}

func (s *Service) readSlowPlayback(ctx context.Context, title core.RatingKey, releaseIDs []string, now int64) (map[slowPlaybackPath]int64, error) {
	if len(releaseIDs) == 0 {
		return nil, nil
	}
	out := make(map[slowPlaybackPath]int64)
	if s.db == nil {
		s.delivery.mu.Lock()
		defer s.delivery.mu.Unlock()
		for key, expires := range s.delivery.slow {
			if key.title == title && expires > now {
				out[key.slowPlaybackPath] = expires
			}
		}
		return out, nil
	}
	// Bound the SQL parameter count even for a large search result. The
	// primary key covers the title and release filter.
	const batchSize = 500
	for start := 0; start < len(releaseIDs); start += batchSize {
		batch := releaseIDs[start:min(start+batchSize, len(releaseIDs))]
		args := make([]any, 0, len(batch)+2)
		args = append(args, int64(title), now)
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx, `
SELECT release_id, source_path, expires_at FROM resolver_slow_playback
WHERE rating_key=? AND expires_at>? AND release_id IN (`+store.Placeholders(len(batch))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path slowPlaybackPath
			var expiry int64
			if err := rows.Scan(&path.releaseID, &path.source, &expiry); err != nil {
				rows.Close()
				return nil, err
			}
			out[path] = expiry
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
