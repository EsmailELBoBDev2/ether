package localmedia

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/partids"
	"github.com/braedonsaunders/ether/internal/store"
)

const localPartCandidates = `f.match_state='matched' AND f.extra_type=''
	AND f.match_kind IN ('movie','episode') AND f.kind IN (?, ?, ?)`

func init() {
	const component = "localmedia_plex_parts"
	store.RegisterAfter(component, "localmedia", "plex_release_parts")
	const schema = `CREATE INDEX local_file_parts_path ON local_file_parts(relpath, file_id);`
	store.Register(component, 1, schema)
	for _, dialect := range []store.Dialect{store.SQLite, store.Postgres} {
		apply := func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, schema); err != nil {
				return err
			}
			var after int64
			for {
				rows, err := tx.QueryContext(ctx, `SELECT f.id FROM local_files f WHERE f.id>? AND `+localPartCandidates+`
					ORDER BY f.id LIMIT 200`, after, KindVideo, KindDisc, KindStrm)
				if err != nil {
					return err
				}
				ids, err := collectFileIDs(rows)
				if err != nil || len(ids) == 0 {
					return err
				}
				if err := publishLocalParts(ctx, tx, dialect, ids); err != nil {
					return err
				}
				after = ids[len(ids)-1]
			}
		}
		if dialect == store.Postgres {
			store.RegisterPostgresApply(component, 1, apply)
		} else {
			store.RegisterSQLiteApply(component, 1, apply)
		}
	}
}

func collectFileIDs(rows *sql.Rows) ([]int64, error) {
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// A changed path can be the primary file or a member of a stack. Refresh
// either owner before the change becomes visible to playback readers.
func (s *Service) publishLocalPartsAtPaths(ctx context.Context, tx *sql.Tx, rootID int64, paths []string) error {
	slices.Sort(paths)
	paths = slices.Compact(paths)
	for chunk := range store.Chunks(paths, 200) {
		args := []any{rootID}
		for _, rel := range chunk {
			args = append(args, rel)
		}
		args = append(args, args...)
		in := store.Placeholders(len(chunk))
		rows, err := tx.QueryContext(ctx, `SELECT id FROM local_files WHERE root_id=? AND relpath IN (`+in+`)
			UNION SELECT p.file_id FROM local_file_parts p JOIN local_files f ON f.id=p.file_id
				WHERE f.root_id=? AND p.relpath IN (`+in+`)`, args...)
		if err != nil {
			return err
		}
		ids, err := collectFileIDs(rows)
		if err != nil {
			return err
		}
		if err := publishLocalParts(ctx, tx, store.DialectOf(s.db), ids); err != nil {
			return err
		}
	}
	return nil
}

func publishLocalParts(ctx context.Context, tx *sql.Tx, dialect store.Dialect, ids []int64) error {
	for chunk := range store.Chunks(ids, 200) {
		if err := publishLocalPartBatch(ctx, tx, dialect, chunk); err != nil {
			return err
		}
	}
	return nil
}

func publishLocalPartBatch(ctx context.Context, tx *sql.Tx, dialect store.Dialect, ids []int64) error {
	args := []any{KindVideo, KindDisc, KindStrm}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `WITH eligible AS (SELECT f.id FROM local_files f WHERE `+localPartCandidates+
		` AND f.id IN (`+store.Placeholders(len(ids))+`)) `+releaseFilesSQL(true), args...)
	if err != nil {
		return err
	}
	hits, err := scanReleaseHits(rows, false)
	rows.Close()
	if err != nil {
		return err
	}
	stacks, err := readStackManifests(ctx, tx, dialect, ids, "", false)
	if err != nil {
		return err
	}
	for _, hit := range hits[0] {
		stack := stacks[hit.ID]
		if errors.Is(stack.err, core.ErrNotAvailable) {
			continue
		}
		if hit.MatchKind == "movie" {
			hit.Episodes = nil
		}
		release := []string{ReleaseIDFor(stack.manifest.releaseGUID(hit.File))}
		if hit.MatchKind == "movie" {
			if err := partids.Publish(ctx, tx, hit.TitleKey, release); err != nil {
				return err
			}
			continue
		}
		if hit.TMDB > 0 {
			for _, ep := range hit.Episodes {
				key := core.EpisodeKey(hit.TMDB, ep.Season, ep.Episode)
				if err := partids.Publish(ctx, tx, key, release); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
