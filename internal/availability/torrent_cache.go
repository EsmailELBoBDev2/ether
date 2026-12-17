package availability

import (
	"context"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/debrid"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("availability_torrent_file_evidence", "availability_gate", "catalog")
	// Early movie admissions based solely on a cache hit must be checked
	// again. Keep independent search, playback and non-torrent evidence.
	const legacyHit = `protocol='torrent' AND (reason='Cached by a configured debrid provider'
 OR (check_result='verified' AND reason='Source passed a saved check'))`
	store.Register("availability_torrent_file_evidence", 1, `
DELETE FROM availability_gate
 WHERE closed=0
 AND rating_key IN (SELECT key FROM catalog_titles WHERE type='movie')
 AND EXISTS (SELECT 1 FROM availability_releases
  WHERE rating_key=availability_gate.rating_key AND source_id=availability_gate.source_id AND `+legacyHit+`)
 AND NOT EXISTS (SELECT 1 FROM availability_releases
  WHERE rating_key=availability_gate.rating_key AND state='verified' AND NOT (`+legacyHit+`));
UPDATE availability_releases SET state='observed',reason='',verified_at=0,first_verified=0,
 checked_id='',check_at=0,check_result='',check_scope='',next_check=0
 WHERE `+legacyHit+` AND rating_key IN (SELECT key FROM catalog_titles WHERE type='movie');
`)
}

func (s *Service) hasTorrentCacheCheck() bool {
	return s.d.CacheCheckFiles != nil || s.d.CacheCheck != nil
}

func (s *Service) checkTorrentCache(ctx context.Context, hashes []string) (map[string]bool, map[string][][]debrid.File, bool) {
	if s.d.CacheCheckFiles != nil {
		return s.d.CacheCheckFiles(ctx, hashes)
	}
	cached, definitive := s.d.CacheCheck(ctx, hashes)
	return cached, nil, definitive
}

func cachedTorrentRejection(title core.Title, target *core.ReleaseTarget, lists [][]debrid.File, now time.Time) string {
	if len(lists) == 0 {
		if title.Type == core.TypeMovie && (title.HomeVideoReleased.IsZero() || title.HomeVideoReleased.After(now)) {
			return "Could not check which files are in this copy"
		}
		return ""
	}
	if cachedTorrentFilesMatch(lists, target) {
		return ""
	}
	return "This copy has no matching video file"
}

func cachedTorrentFilesMatch(lists [][]debrid.File, target *core.ReleaseTarget) bool {
	if target == nil {
		return false
	}
	for _, files := range lists {
		if file, err := debrid.ChooseFile(files, target); err == nil && file.Path != "" {
			return true
		}
	}
	return false
}
