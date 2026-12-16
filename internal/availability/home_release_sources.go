package availability

import (
	"context"
	"database/sql"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/releaseparse"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	const component = "availability_home_release_sources"
	store.RegisterAfter(component, "availability", "catalog_home_release_sources")
	store.Register(component, 1, "SELECT 1;")
	store.RegisterApply(component, 1, backfillHomeReleaseSources)
}

func isHomeRelease(source core.Source) bool {
	switch source {
	case core.SourceDVD, core.SourceBluRay, core.SourceRemux, core.SourceWEBDL, core.SourceWEBRip, core.SourceHDTV:
		return true
	}
	return false
}

// Older observations already hold their original names, even if they were
// never checked. Import them once using the same source parser as new results.
func backfillHomeReleaseSources(ctx context.Context, tx *sql.Tx) error {
	var lastKey int64
	var lastID, lastSource string
	for {
		rows, err := tx.QueryContext(ctx, `SELECT rating_key,id,source_id,name
FROM availability_releases WHERE (id,rating_key,source_id)>(?,?,?)
ORDER BY id,rating_key,source_id LIMIT 500`, lastID, lastKey, lastSource)
		if err != nil {
			return err
		}
		var keys []core.RatingKey
		count := 0
		for rows.Next() {
			var name string
			if err := rows.Scan(&lastKey, &lastID, &lastSource, &name); err != nil {
				rows.Close()
				return err
			}
			key := core.RatingKey(lastKey)
			if key.Kind() == core.KindMovie && isHomeRelease(releaseparse.Parse(name).Source) {
				keys = append(keys, key)
			}
			count++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err := insertHomeReleaseSources(ctx, tx, keys); err != nil {
			return err
		}
		if count < 500 {
			return nil
		}
	}
}

type homeReleaseWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertHomeReleaseSources(ctx context.Context, db homeReleaseWriter, keys []core.RatingKey) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(keys))
	for _, key := range keys {
		args = append(args, key)
	}
	values := strings.TrimSuffix(strings.Repeat("(?),", len(keys)), ",")
	res, err := db.ExecContext(ctx, "INSERT INTO catalog_home_release_sources(key) VALUES "+values+" ON CONFLICT(key) DO NOTHING", args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Service) acceptObservedHomeReleases(ctx context.Context, keys []core.RatingKey, accepted map[core.RatingKey]bool) {
	for batch := range store.Chunks(keys, 500) {
		args := make([]any, 0, len(batch))
		for _, key := range batch {
			args = append(args, key)
		}
		rows, err := s.db.QueryContext(ctx, "SELECT key FROM catalog_home_release_sources WHERE key IN ("+store.Placeholders(len(batch))+")", args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var key core.RatingKey
			if rows.Scan(&key) == nil {
				accepted[key] = true
			}
		}
		rows.Close()
	}
}
