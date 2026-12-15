package keep

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

const holdColumns = `id,release_id,protocol,content_key,vault_key,name,created_at,verified_at`

func scanHold(row *sql.Row) (Hold, error) {
	var h Hold
	var created, verified int64
	err := row.Scan(&h.ID, &h.ReleaseID, &h.Protocol, &h.ContentKey, &h.VaultKey, &h.Name, &created, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		return Hold{}, ErrNotFound
	}
	h.CreatedAt, h.VerifiedAt = fromMS(created), fromMS(verified)
	return h, err
}

func (s *Store) Hold(ctx context.Context, id int64) (Hold, error) {
	return scanHold(s.db.QueryRowContext(ctx, `SELECT `+holdColumns+` FROM keep_holds WHERE id=?`, id))
}

func hasID(key, prefix string) bool {
	return strings.HasPrefix(key, prefix) && len(key) > len(prefix) && !strings.Contains(key, "|file:")
}

// PutHold uses the unscoped content identity. File selection belongs on
// the binding, so a pack can supply more than one episode.
func (s *Store) PutHold(ctx context.Context, h Hold) (Hold, error) {
	h.ContentKey = strings.TrimSpace(h.ContentKey)
	switch h.Protocol {
	case core.ProtocolTorrent:
		h.ContentKey = strings.ToLower(h.ContentKey)
	case core.ProtocolUsenet, "usenet":
		h.Protocol = "usenet"
		if !hasID(h.ContentKey, "pre:") && !hasID(h.ContentKey, "nzb:") {
			return Hold{}, fmt.Errorf("keep: invalid Usenet identity")
		}
	default:
		return Hold{}, fmt.Errorf("keep: unknown protocol")
	}
	if h.ReleaseID == "" || h.ContentKey == "" {
		return Hold{}, fmt.Errorf("keep: missing release or content identity")
	}
	return scanHold(s.db.QueryRowContext(ctx, `INSERT INTO keep_holds(release_id,protocol,content_key,vault_key,name,created_at,verified_at) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(protocol,content_key) DO UPDATE SET
 release_id=excluded.release_id,
 vault_key=CASE WHEN excluded.vault_key<>'' THEN excluded.vault_key ELSE keep_holds.vault_key END,
 name=CASE WHEN excluded.name<>'' THEN excluded.name ELSE keep_holds.name END,
 verified_at=CASE WHEN excluded.verified_at>keep_holds.verified_at THEN excluded.verified_at ELSE keep_holds.verified_at END RETURNING `+holdColumns,
		h.ReleaseID, h.Protocol, h.ContentKey, h.VaultKey, h.Name, ms(s.now()), ms(h.VerifiedAt)))
}

// RekeyUsenet resolves a provisional hold after fetching the NZB. On a
// collision the known content row wins. Preserve its vault key and keep
// matched account items protected even when both holds name the same item.
func (s *Store) RekeyUsenet(ctx context.Context, id int64, key string) (Hold, error) {
	if !hasID(key, "nzb:") {
		return Hold{}, fmt.Errorf("keep: invalid content id")
	}
	var out Hold
	err := s.tx(ctx, func(tx *sql.Tx) error {
		h, err := scanHold(tx.QueryRowContext(ctx, `UPDATE keep_holds SET name=name WHERE id=? RETURNING `+holdColumns, id))
		if err != nil {
			return err
		}
		if h.Protocol != "usenet" || !hasID(h.ContentKey, "pre:") {
			return ErrStale
		}
		out, err = scanHold(tx.QueryRowContext(ctx, `UPDATE keep_holds SET content_key=? WHERE id=? AND NOT EXISTS(
 SELECT 1 FROM keep_holds WHERE protocol='usenet' AND content_key=?) RETURNING `+holdColumns, key, id, key))
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		out, err = scanHold(tx.QueryRowContext(ctx, `INSERT INTO keep_holds(release_id,protocol,content_key,vault_key,name,created_at,verified_at)
VALUES(?,'usenet',?,?,?,?,?) ON CONFLICT(protocol,content_key) DO UPDATE SET
 vault_key=CASE WHEN keep_holds.vault_key='' THEN excluded.vault_key ELSE keep_holds.vault_key END,
 verified_at=CASE WHEN excluded.verified_at>keep_holds.verified_at THEN excluded.verified_at ELSE keep_holds.verified_at END RETURNING `+holdColumns, h.ReleaseID, key, h.VaultKey, h.Name, ms(h.CreatedAt), ms(h.VerifiedAt)))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE keep_bindings SET hold_id=?,revision=revision+1 WHERE hold_id=?`, out.ID, id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO keep_routes(hold_id,provider_id,item_id,origin,status,misses,seen_generation,seen_at,updated_at)
SELECT ?,provider_id,item_id,origin,status,misses,seen_generation,seen_at,updated_at FROM keep_routes WHERE hold_id=?
ON CONFLICT(hold_id,provider_id,item_id) DO UPDATE SET
 origin=CASE WHEN excluded.origin='matched' THEN excluded.origin ELSE keep_routes.origin END,
 status=CASE WHEN excluded.updated_at>keep_routes.updated_at THEN excluded.status ELSE keep_routes.status END,
 misses=CASE WHEN excluded.updated_at>keep_routes.updated_at THEN excluded.misses ELSE keep_routes.misses END,
 seen_generation=CASE WHEN excluded.seen_generation>keep_routes.seen_generation THEN excluded.seen_generation ELSE keep_routes.seen_generation END,
 seen_at=CASE WHEN excluded.seen_at>keep_routes.seen_at THEN excluded.seen_at ELSE keep_routes.seen_at END,
 updated_at=CASE WHEN excluded.updated_at>keep_routes.updated_at THEN excluded.updated_at ELSE keep_routes.updated_at END`, out.ID, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM keep_holds WHERE id=?`, id)
		return err
	})
	return out, err
}

// Publish commits the hold, route and file choice for a job together.
// The persisted job supplies both revision guards, even after a restart.
func (s *Store) Publish(ctx context.Context, j Job, h Hold, r Route, b Binding) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		st := s.WithTx(tx)
		k, err := lockKeep(ctx, tx, j.KeepID)
		if err != nil {
			return err
		}
		job, err := scanJob(tx.QueryRowContext(ctx, `UPDATE keep_jobs SET revision=revision WHERE id=? AND revision=? RETURNING `+jobColumns, j.ID, j.Revision))
		if errors.Is(err, ErrNotFound) {
			return ErrStale
		}
		if err != nil {
			return err
		}
		if job.KeepID != k.ID || job.Status == JobCancelled || job.Status == JobDone || job.Status == JobFailed {
			return ErrStale
		}
		h, err = st.PutHold(ctx, h)
		if err != nil {
			return err
		}
		r.HoldID = h.ID
		if err := st.PutRoute(ctx, r); err != nil {
			return err
		}
		b.KeepID, b.TitleKey, b.HoldID = k.ID, job.TitleKey, h.ID
		b.KeepRevision, b.Revision = job.KeepRevision, job.BindingRevision
		return st.bindLocked(ctx, k, b)
	})
}

// Bind changes only the choice. Revision zero is the initial choice.
func (s *Store) Bind(ctx context.Context, b Binding) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		k, err := lockKeep(ctx, tx, b.KeepID)
		if err != nil {
			return err
		}
		return s.WithTx(tx).bindLocked(ctx, k, b)
	})
}

func (s *Store) bindLocked(ctx context.Context, k Keep, b Binding) error {
	if b.HoldID == 0 || b.BoundBy != BoundByAdd && b.BoundBy != BoundByMatch && b.BoundBy != BoundByDelivery {
		return fmt.Errorf("keep: invalid binding")
	}
	if b.BoundAt.IsZero() {
		b.BoundAt = s.now()
	}
	if k.Revision != b.KeepRevision {
		return ErrStale
	}
	if !k.covers(b.TitleKey) {
		return fmt.Errorf("keep: invalid binding title")
	}
	var err error
	var res sql.Result
	if b.Revision == 0 && k.Scope == ScopeShow {
		res, err = s.db.ExecContext(ctx, `INSERT INTO keep_bindings(keep_id,title_key,hold_id,file_path,file_size,bound_by,bound_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, b.KeepID, b.TitleKey, b.HoldID, b.FilePath, b.FileSize, b.BoundBy, ms(b.BoundAt))
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE keep_bindings SET hold_id=?,file_path=?,file_size=?,bound_by=?,bound_at=?,revision=revision+1 WHERE keep_id=? AND title_key=? AND revision=?`, b.HoldID, b.FilePath, b.FileSize, b.BoundBy, ms(b.BoundAt), b.KeepID, b.TitleKey, b.Revision)
	}
	return changed(res, err)
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrStale
	}
	return err
}

// Unbind clears the file choice while retaining the title's history.
func (s *Store) Unbind(ctx context.Context, b Binding) error {
	return changed(s.db.ExecContext(ctx, `UPDATE keep_bindings SET hold_id=NULL,file_path='',file_size=0,bound_by='',bound_at=0,revision=revision+1 WHERE keep_id=? AND title_key=? AND revision=?`, b.KeepID, b.TitleKey, b.Revision))
}

// UpdateHistory writes a title's loss window and put-back count.
func (s *Store) UpdateHistory(ctx context.Context, b Binding) error {
	times := make([]int64, len(b.RecentLosses))
	for i, t := range b.RecentLosses {
		times[i] = ms(t)
	}
	raw, err := json.Marshal(times)
	if err != nil {
		return err
	}
	return changed(s.db.ExecContext(ctx, `UPDATE keep_bindings SET recent_losses=?,put_backs=?,revision=revision+1 WHERE keep_id=? AND title_key=? AND revision=?`, string(raw), b.PutBacks, b.KeepID, b.TitleKey, b.Revision))
}

// Bindings includes titles awaiting a choice.
func (s *Store) Bindings(ctx context.Context, id int64) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.keep_id,b.title_key,COALESCE(b.hold_id,0),b.file_path,b.file_size,b.bound_by,b.bound_at,b.revision,b.recent_losses,b.put_backs,k.revision FROM keep_bindings b JOIN keep_titles k ON k.id=b.keep_id WHERE b.keep_id=? ORDER BY b.title_key`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		var at int64
		var raw string
		if err := rows.Scan(&b.KeepID, &b.TitleKey, &b.HoldID, &b.FilePath, &b.FileSize, &b.BoundBy, &at, &b.Revision, &raw, &b.PutBacks, &b.KeepRevision); err != nil {
			return nil, err
		}
		var times []int64
		if err := json.Unmarshal([]byte(raw), &times); err != nil {
			return nil, err
		}
		for _, v := range times {
			b.RecentLosses = append(b.RecentLosses, fromMS(v))
		}
		b.BoundAt = fromMS(at)
		out = append(out, b)
	}
	return out, rows.Err()
}
