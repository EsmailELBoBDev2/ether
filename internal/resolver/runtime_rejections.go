package resolver

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.Register("resolver", 25, `SELECT 1;`)
	store.RegisterApply("resolver", 25, reconsiderEpisodeRuntimeRejections)
}

func reconsiderEpisodeRuntimeRejections(ctx context.Context, tx *sql.Tx) error {
	// The legacy rejection record did not retain a probe duration or a cause.
	// Retry unlabelled episode releases under the new rule. Owner actions
	// have their own durable block records and remain in force.
	rows, err := tx.QueryContext(ctx, `
SELECT r.rating_key, r.release_id, r.release_json
FROM resolver_rejected r
WHERE NOT EXISTS (SELECT 1 FROM resolver_bad b WHERE b.release_id=r.release_id AND b.manual=1)
  AND NOT EXISTS (SELECT 1 FROM resolver_title_blocks b WHERE b.rating_key=r.rating_key AND b.release_id=r.release_id)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	retry := make(map[core.RatingKey][]string)
	for rows.Next() {
		var key core.RatingKey
		var id, raw string
		if err := rows.Scan(&key, &id, &raw); err != nil {
			return err
		}
		var rel core.Release
		if key.Kind() == core.KindEpisode && json.Unmarshal([]byte(raw), &rel) == nil && rel.RuntimeRejection == "" {
			retry[key] = append(retry[key], id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// Warm replacement could promote a runtime mismatch to a global mark.
	// Handle those marks independently, including releases whose rejection
	// was already removed by the ranged-pack migration.
	rows, err = tx.QueryContext(ctx, `SELECT release_id,rating_key,reason FROM resolver_bad WHERE manual=0 AND reason LIKE '%runtime%'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var unblock []string
	for rows.Next() {
		var id, reason string
		var key core.RatingKey
		if err := rows.Scan(&id, &key, &reason); err != nil {
			return err
		}
		if key.Kind() == core.KindEpisode && (strings.HasSuffix(reason, "runtime doesn't match this title") ||
			strings.HasSuffix(reason, "alternate runtime differs from this title")) {
			unblock = append(unblock, id)
			if _, ok := retry[key]; !ok {
				retry[key] = nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range unblock {
		if _, err := tx.ExecContext(ctx, `DELETE FROM resolver_bad WHERE release_id=? AND manual=0`, id); err != nil {
			return err
		}
	}
	for key, ids := range retry {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM resolver_rejected WHERE rating_key=? AND release_id=?`, int64(key), id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM resolver_availability WHERE rating_key=? AND available=0`, int64(key)); err != nil {
			return err
		}
	}
	return nil
}

// allowRuntimeRelease clears only a runtime verdict and only for this title.
func (s *Service) allowRuntimeRelease(ctx context.Context, key core.RatingKey, id string) error {
	s.rejectionWriteMu.Lock()
	defer s.rejectionWriteMu.Unlock()

	if s.db != nil {
		var raw string
		err := s.db.QueryRowContext(ctx, `SELECT release_json FROM resolver_rejected WHERE rating_key=? AND release_id=?`, int64(key), id).Scan(&raw)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		var rel core.Release
		if err == nil && json.Unmarshal([]byte(raw), &rel) == nil && rel.RuntimeRejection != "" {
			if _, err := s.db.ExecContext(ctx, `DELETE FROM resolver_rejected WHERE rating_key=? AND release_id=? AND release_json=?`, int64(key), id, raw); err != nil {
				return err
			}
		}
		s.loadRejectionsFor(ctx, key)
	} else {
		s.mu.Lock()
		kept := s.rejections[key][:0]
		for _, rel := range s.rejections[key] {
			if rel.ID != id || rel.RuntimeRejection == "" {
				kept = append(kept, rel)
			}
		}
		s.rejections[key] = kept
		s.mu.Unlock()
	}
	s.invalidateVersionPrechecks(key)
	s.notify("rejections:" + key.String())
	return s.forgetAvailability(ctx, key)
}

func (h *consoleAPI) allowRuntimeRelease(w http.ResponseWriter, r *http.Request) {
	key, ok := parseKey(w, r.PathValue("key"), true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id == "" || len(id) > 200 {
		consoleError(w, http.StatusBadRequest, "invalid", "Invalid release")
		return
	}
	if err := h.s.allowRuntimeRelease(r.Context(), key, id); err != nil {
		h.fail(w, err)
		return
	}
	h.invalidate(key)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) consoleRuntimeRejection(key core.RatingKey, rel core.Release) core.Release {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, blocked := s.titleBlocks[key][rel.ID]; blocked {
		return core.Release{}
	}
	return releaseRejection(s.rejections[key], rel)
}
