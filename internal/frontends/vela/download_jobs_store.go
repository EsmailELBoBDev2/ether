package vela

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/braedonsaunders/ether/internal/blobcache"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	store.RegisterAfter("vela_downloads", "auth", "safety")
	store.Register("vela_downloads", 1, `
CREATE TABLE vela_download_admission (id INTEGER PRIMARY KEY);
INSERT INTO vela_download_admission (id) VALUES (1);
CREATE TABLE vela_download_jobs (
	id TEXT PRIMARY KEY,
	viewer_id BIGINT NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
	device TEXT NOT NULL,
	request_key TEXT NOT NULL,
	digest TEXT NOT NULL,
	title BIGINT NOT NULL,
	node TEXT NOT NULL,
	boot TEXT NOT NULL,
	state TEXT NOT NULL,
	lease_until BIGINT NOT NULL,
	created BIGINT NOT NULL,
	changed BIGINT NOT NULL,
	expires BIGINT NOT NULL DEFAULT 0,
	payload TEXT NOT NULL,
	UNIQUE (viewer_id, device, request_key)
);
CREATE INDEX vela_download_jobs_state ON vela_download_jobs(state, viewer_id);
CREATE INDEX vela_download_jobs_title ON vela_download_jobs(title);
`)
	store.RegisterViewerTable("vela_downloads", "vela_download_jobs", "viewer_id", store.ViewerMergeDrop)
}

type preparedJob struct {
	ID, Device, Key, Digest, Node, Boot, State string
	Viewer                                     int64
	Title                                      core.RatingKey
	Created, Changed, Expires                  int64
	preparedPayload
}

type preparedPayload struct {
	PoolID                              string
	Version, Release, Fingerprint, Name string
	Recipe                              core.QualityVariant
	Estimate                            int64
	Remote, Delegated                   bool
	Progress                            *float64      `json:",omitempty"`
	Artifact                            blobcache.Ref `json:",omitempty"`
	Size                                int64         `json:",omitempty"`
	ETag, Problem                       string
	Sidecars                            map[string]string `json:",omitempty"`
	SidecarTracks                       []object          `json:",omitempty"`
	Media                               *core.MediaInfo   `json:",omitempty"`
	Markers                             []object          `json:",omitempty"`
}

const preparedColumns = "id, viewer_id, device, request_key, digest, title, node, boot, state, created, changed, expires, payload"

func scanPrepared(row interface{ Scan(...any) error }) (preparedJob, error) {
	var j preparedJob
	var payload string
	err := row.Scan(&j.ID, &j.Viewer, &j.Device, &j.Key, &j.Digest, &j.Title, &j.Node, &j.Boot, &j.State,
		&j.Created, &j.Changed, &j.Expires, &payload)
	if err == nil {
		err = json.Unmarshal([]byte(payload), &j.preparedPayload)
	}
	return j, err
}

func (j preparedJob) pending() bool {
	switch j.State {
	case "queued", "preparing", "encoding", "finalizing":
		return true
	}
	return false
}

func (i *instance) preparedByID(ctx context.Context, id string, viewer int64, device string) (preparedJob, error) {
	return scanPrepared(i.db.QueryRowContext(ctx, "SELECT "+preparedColumns+" FROM vela_download_jobs WHERE id=? AND viewer_id=? AND device=?", id, viewer, device))
}

func (i *instance) preparedByKey(ctx context.Context, key string, viewer int64, device string) (preparedJob, error) {
	return scanPrepared(i.db.QueryRowContext(ctx, "SELECT "+preparedColumns+" FROM vela_download_jobs WHERE request_key=? AND viewer_id=? AND device=?", key, viewer, device))
}

func (i *instance) lockPrepared(ctx context.Context) (*sql.Tx, error) {
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	// Take the writer lock before reading counts on SQLite; the same row
	// serializes admissions and claims across PostgreSQL workers.
	if _, err := tx.ExecContext(ctx, "UPDATE vela_download_admission SET id=id WHERE id=1"); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (i *instance) writePrepared(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, j preparedJob, prior string) (bool, error) {
	payload, err := json.Marshal(j.preparedPayload)
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE vela_download_jobs
		SET state=?, changed=CASE WHEN state=? THEN changed ELSE ? END, expires=?, payload=?
		WHERE id=? AND state=? AND node=? AND boot=?
		AND (state NOT IN ('queued','preparing','encoding','finalizing') OR lease_until>?)`,
		j.State, j.State, i.serverNow().UnixMilli(), j.Expires, string(payload), j.ID, prior, j.Node, j.Boot, i.serverNow().UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (i *instance) maintainPrepared(ctx context.Context, startup bool) {
	now := i.serverNow()
	where := "lease_until<=?"
	args := []any{now.UnixMilli()}
	if startup {
		where += " OR (node=? AND boot<>?)"
		args = append(args, i.prepared.node, i.prepared.boot)
	}
	rows, err := i.db.QueryContext(ctx, "SELECT "+preparedColumns+` FROM vela_download_jobs
		WHERE state IN ('queued','preparing','encoding','finalizing') AND (`+where+")", args...)
	if err != nil {
		return
	}
	var abandoned []preparedJob
	for rows.Next() {
		if j, err := scanPrepared(rows); err == nil {
			abandoned = append(abandoned, j)
		}
	}
	_ = rows.Close()
	for _, j := range abandoned {
		prior := j.State
		j.State, j.Problem, j.Progress = "failed", "server_restarted", nil
		payload, err := json.Marshal(j.preparedPayload)
		if err != nil {
			continue
		}
		match := append([]any{now.UnixMilli(), string(payload), j.ID, prior}, args...)
		res, err := i.db.ExecContext(ctx, `UPDATE vela_download_jobs SET state='failed',changed=?,payload=?
			WHERE id=? AND state=? AND (`+where+")", match...)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				i.recordPreparedFailure(j)
			}
		}
	}
	_, _ = i.db.ExecContext(ctx, `DELETE FROM safety_prepared_download_reservations WHERE id IN
		(SELECT id FROM vela_download_jobs WHERE state IN ('failed','cancelled','expired','ready'))`)
	_, _ = i.db.ExecContext(ctx, `DELETE FROM vela_download_jobs WHERE
		(state IN ('failed','cancelled','expired') AND changed<=?)
		OR (state='ready' AND expires<=?)`, now.Add(-24*time.Hour).UnixMilli(), now.Add(-24*time.Hour).UnixMilli())
}
