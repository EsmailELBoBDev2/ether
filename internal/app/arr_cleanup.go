package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/google/uuid"
)

type arrCleanup struct {
	Old, Next config.ArrIntegration
	Webhook   bool
	Downloads bool
}

func (a *App) enqueueArrCleanup(ctx context.Context, tx *sql.Tx, job arrCleanup) error {
	id := uuid.NewString()
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	sealed, err := a.cfg.Seal("arr-cleanup:"+id, raw)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO library_arr_cleanup(id,connection_id,queued_at,payload) VALUES(?,?,?,?)`,
		id, job.Old.ID, time.Now().UnixNano(), base64.StdEncoding.EncodeToString(sealed))
	return err
}

func (a *App) retryArrCleanup(ctx context.Context) {
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT connection_id FROM library_arr_cleanup`)
	if err != nil {
		return
	}
	var connections []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			break
		}
		connections = append(connections, id)
	}
	rows.Close()
	for _, id := range connections {
		if ctx.Err() != nil {
			return
		}
		a.arrMu.Lock()
		cleanupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		a.finishArrCleanup(cleanupCtx, id)
		cancel()
		a.arrMu.Unlock()
	}
}

// Called with arrMu held. The session lock prevents a request and the worker
// on another node from cleaning up the same registration concurrently.
func (a *App) finishArrCleanup(ctx context.Context, connection string) {
	unlock, acquired, err := store.TrySessionLock(ctx, a.db, "arr-cleanup:"+connection)
	if err != nil || !acquired {
		return
	}
	if unlock != nil {
		defer unlock()
	}
	for ctx.Err() == nil {
		err := a.applyNextArrCleanup(ctx, connection)
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil {
			if a.log != nil {
				a.log.Warn("Could not finish Arr connection cleanup", "connection", connection, "err", err)
			}
			return
		}
	}
}

func (a *App) applyNextArrCleanup(ctx context.Context, connection string) error {
	var id, payload string
	if err := a.db.QueryRowContext(ctx, `SELECT id,payload FROM library_arr_cleanup
		WHERE connection_id=? ORDER BY queued_at,id LIMIT 1`, connection).Scan(&id, &payload); err != nil {
		return err
	}
	sealed, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return err
	}
	raw, err := a.cfg.Unseal("arr-cleanup:"+id, sealed)
	if err != nil {
		return err
	}
	var job arrCleanup
	if err := json.Unmarshal(raw, &job); err != nil {
		return err
	}
	var webhookErr, downloadsErr error
	if job.Webhook {
		webhookErr = a.removeArrWebhook(ctx, job.Old)
		if webhookErr != nil && job.Next.URL != "" && job.Next.URL != job.Old.URL {
			webhookErr = a.removeArrWebhookAt(ctx, job.Old, job.Next)
		}
	}
	if job.Downloads {
		// A node without download handling cannot finish work for the node
		// that registered these clients.
		if a.arrDownloads == nil {
			var exists bool
			downloadsErr = a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM arr_download_connections WHERE connection_id=?)`, connection).Scan(&exists)
			if downloadsErr == nil && exists {
				downloadsErr = errors.New("Arr download handling is unavailable for cleanup")
			}
		} else {
			downloadsErr = a.syncArrDownloadClient(ctx, job.Old, false, true)
		}
	}
	if err := errors.Join(webhookErr, downloadsErr); err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `DELETE FROM library_arr_cleanup WHERE id=?`, id)
	return err
}
