package pluginitems

import (
	"context"
	"database/sql"
	"errors"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

const shelfRecordingAdmissionDDL = `
CREATE TABLE plugin_shelf_admission_recording_viewer (
	viewer_id BIGINT NOT NULL, library_id BIGINT NOT NULL, policy_hash TEXT NOT NULL,
	PRIMARY KEY(viewer_id,library_id)
);
CREATE INDEX plugin_shelf_admission_recording_policy ON plugin_shelf_admission_recording_viewer(library_id,policy_hash);
`

func init() {
	store.RegisterAfter("pluginitems", "state_recording_prefs")
	store.RegisterLocalTable("plugin_shelf_admission_recording_viewer")
	store.RegisterRecordingShelfWrite(func(ctx context.Context, tx *sql.Tx, d store.Dialect, viewer int64, changed map[int64][]core.RatingKey) error {
		var libraries []core.LibraryID
		var keys []core.RatingKey
		for library, affected := range changed {
			if len(affected) != 0 {
				libraries = append(libraries, core.LibraryID(library))
				keys = append(keys, affected...)
			}
		}
		if len(libraries) == 0 {
			return nil
		}
		if err := markShelfAdmissionKeys(ctx, tx, d, keys); err != nil {
			return err
		}
		if err := maintainShelfAdmissions(ctx, tx, d, libraries...); err != nil {
			return err
		}
		for _, library := range libraries {
			if err := publishShelfRecordingAdmission(ctx, tx, d, viewer, library); err != nil {
				return err
			}
		}
		return nil
	})
}

func shelfRecordingPredicate(key string) string {
	return "NOT EXISTS (SELECT 1 FROM state_recording_hidden h WHERE h.user_id=? AND h.item_key=" + key + ")"
}

func withShelfRecordingAdmission(p shelfAdmissionProgram, viewer int64) shelfAdmissionProgram {
	p.where = "(" + p.where + ") AND " + shelfRecordingPredicate(pluginRatingKeySQL("i.seq"))
	p.args = append(append([]any(nil), p.args...), viewer)
	return digestShelfAdmission(p)
}

// Only viewers with an actual recording preference need an individual
// profile. Everyone else continues to share the base admission generation.
func publishShelfRecordingAdmission(ctx context.Context, tx *sql.Tx, d store.Dialect, viewer int64, library core.LibraryID) error {
	var hidden bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM state_recording_hidden WHERE user_id=? AND library_id=?)",
		viewer, library).Scan(&hidden); err != nil {
		return err
	}
	if !hidden {
		if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_shelf_admission_recording_viewer WHERE viewer_id=? AND library_id=?", viewer, library); err != nil {
			return err
		}
		return pruneShelfAdmissionRows(ctx, tx, library)
	}
	var base shelfAdmissionProgram
	err := tx.QueryRowContext(ctx, `SELECT p.policy_hash,p.predicate,p.arguments,p.movie_sql,p.cutoff_ts,p.now_ts,p.window_seconds,p.allow_upcoming FROM plugin_shelf_admission_policy p
		JOIN plugin_shelf_admission_viewer v ON v.library_id=p.library_id AND v.policy_hash=p.policy_hash
		WHERE v.viewer_id=? AND v.library_id=?`, viewer, library).Scan(&base.hash, &base.where, &base.encoded, &base.watermark.movieSQL, &base.watermark.cutoff, &base.watermark.now, &base.watermark.window, &base.watermark.upcoming)
	if errors.Is(err, sql.ErrNoRows) {
		// An upgraded viewer's first policy write will register the base
		// policy. Until then their original exact SQL browse remains valid.
		return nil
	}
	if err != nil {
		return err
	}
	if err := decodeShelfAdmissionArgs(&base); err != nil {
		return err
	}
	p := withShelfRecordingAdmission(base, viewer)
	if err := ensureShelfAdmissionProgram(ctx, tx, d, library, p); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_shelf_admission_recording_viewer VALUES(?,?,?)
		ON CONFLICT(viewer_id,library_id) DO UPDATE SET policy_hash=excluded.policy_hash`, viewer, library, p.hash); err != nil {
		return err
	}
	return pruneShelfAdmissionRows(ctx, tx, library)
}
