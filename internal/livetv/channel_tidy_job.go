package livetv

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// One writer across nodes. The child set belongs to the singleton until
// its last page is reclaimed. Never put stream payloads in the journal.
func init() {
	store.Register("livetv_cleanup", 1, `
 CREATE TABLE livetv_cleanup_rules(id INTEGER PRIMARY KEY,data TEXT NOT NULL);
 CREATE TABLE livetv_cleanup_job(id INTEGER PRIMARY KEY,holder TEXT NOT NULL,until_ms BIGINT NOT NULL,phase TEXT NOT NULL,data TEXT NOT NULL);
 CREATE TABLE livetv_cleanup_rows(channel_id TEXT PRIMARY KEY,prior TEXT NOT NULL,touched INTEGER NOT NULL DEFAULT 0);`)
}

type tidyIntent struct {
	MembershipChange string
	Request          tidyRequest
	Generation       int64
	Reviewed         []tidyGroup
	Phase            string `json:"-"`
	Holder           string `json:"-"`
}

func (s *Service) tidyClock() string {
	if store.DialectOf(s.o.DB) == store.Postgres {
		return "CAST(EXTRACT(EPOCH FROM clock_timestamp())*1000 AS BIGINT)"
	}
	return "CAST((julianday('now')-2440587.5)*86400000 AS INTEGER)"
}
func tidyOne(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrChannelChanged
	}
	return nil
}
func (s *Service) claimTidy(ctx context.Context, token string, job *tidyIntent) error {
	clock := s.tidyClock()
	return tidyOne(s.o.DB.ExecContext(store.WithSQLiteBackgroundWriter(ctx), "UPDATE livetv_cleanup_job SET holder=?,until_ms="+clock+"+30000 WHERE id=1 AND holder=? AND phase=? AND until_ms<="+clock, token, job.Holder, job.Phase))
}
func (s *Service) renewTidy(ctx context.Context, tx *sql.Tx, token string) error {
	return tidyOne(tx.ExecContext(ctx, "UPDATE livetv_cleanup_job SET until_ms="+s.tidyClock()+"+30000 WHERE id=1 AND holder=?", token))
}

type tidyJournalTiming struct{}

func journalTiming(ctx context.Context) func() {
	if f, _ := ctx.Value(tidyJournalTiming{}).(func(bool)); f != nil {
		f(true)
		return func() { f(false) }
	}
	return func() {}
}
func (s *Service) prepareTidy(ctx context.Context, token string, job tidyIntent, list []ChannelSummary, eligible func(int) bool) error {
	ctx = store.WithSQLiteBackgroundWriter(ctx)
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	err = tidyOne(s.o.DB.ExecContext(ctx, "INSERT INTO livetv_cleanup_job(id,holder,until_ms,phase,data) VALUES(1,?,"+s.tidyClock()+"+30000,'prepare',?) ON CONFLICT(id) DO NOTHING", token, string(data)))
	if err != nil {
		return err
	}
	s.lineupBus.Load().Notify("lineup")
	prior := store.JSONText(store.DialectOf(s.o.DB), "data", "tidy")
	page := func(part []int) error {
		tx, err := s.beginOwnerGroupWrite(ctx)
		if err != nil {
			return err
		}
		defer journalTiming(ctx)()
		defer tx.Rollback()
		if err = s.renewTidy(ctx, tx, token); err != nil {
			return err
		}
		gen, err := tidyGeneration(ctx, tx)
		if err != nil {
			return err
		}
		if gen != job.Generation {
			return ErrChannelChanged
		}
		if len(part) == 0 {
			err = tidyOne(tx.ExecContext(ctx, "UPDATE livetv_cleanup_job SET phase='apply' WHERE holder=?", token))
		} else {
			args := make([]any, len(part))
			for i, pos := range part {
				args[i] = list[pos].ID
			}
			marks := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
			var r sql.Result
			r, err = tx.ExecContext(ctx, "INSERT INTO livetv_cleanup_rows(channel_id,prior) SELECT id,COALESCE("+prior+",'{}') FROM livetv_channels WHERE id IN ("+marks+")", args...)
			if err == nil {
				n, e := r.RowsAffected()
				if e != nil {
					return e
				}
				if n != int64(len(args)) {
					return ErrChannelChanged
				}
			}
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	for part := range tidyUndoPositions(len(list), 128, eligible) {
		if err = page(part); err != nil {
			return err
		}
	}
	return page(nil)
}

type tidyChild struct{ keepOriginal, touched bool }

func (s *Service) tidyChildren(ctx context.Context) (map[string]tidyChild, error) {
	rows, err := s.o.DB.QueryContext(ctx, "SELECT channel_id,prior,touched FROM livetv_cleanup_rows")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]tidyChild{}
	for rows.Next() {
		var id string
		var raw []byte
		var touched int
		if err := rows.Scan(&id, &raw, &touched); err != nil {
			return nil, err
		}
		var t ChannelTidy
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, err
		}
		out[id] = tidyChild{t.KeepOriginal, touched == 1}
	}
	return out, rows.Err()
}

func (s *Service) markTidy(ctx context.Context, tx *sql.Tx, token string, patches []channelPatchEntry, remove []string, finish bool, p tidyPolicy) error {
	if err := s.renewTidy(ctx, tx, token); err != nil {
		return err
	}
	if !finish {
		args := make([]any, 0, len(remove)+len(patches))
		for _, id := range remove {
			args = append(args, id)
		}
		for _, entry := range patches {
			args = append(args, entry.id)
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
		r, err := tx.ExecContext(ctx, "UPDATE livetv_cleanup_rows SET touched=1 WHERE channel_id IN ("+marks+")", args...)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(len(args)) {
			return ErrChannelChanged
		}
		return nil
	}
	if len(p.Clean.Groups) == 0 && p.Notice == "" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM livetv_cleanup_rules WHERE id=1"); err != nil {
			return err
		}
	} else {
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO livetv_cleanup_rules(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", string(data)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE livetv_channel_epoch SET generation=generation+1 WHERE id=1"); err != nil {
		return err
	}
	return tidyOne(tx.ExecContext(ctx, "UPDATE livetv_cleanup_job SET phase='done' WHERE holder=?", token))
}

// A failed preparation made no changes. A failed application retains the
// reviewed IDs. Only the holder may reclaim children or yield the lease.
func (s *Service) releaseTidy(parent context.Context, token string) {
	ctx, cancel := context.WithTimeout(store.WithSQLiteBackgroundWriter(context.WithoutCancel(parent)), 15*time.Second)
	defer cancel()
	if err := s.finishTidy(ctx, token); err != nil {
		s.wakeTidyRecovery()
	}
}
func (s *Service) finishTidy(ctx context.Context, token string) error {
	var phase string
	err := s.o.DB.QueryRowContext(ctx, "SELECT phase FROM livetv_cleanup_job WHERE holder=?", token).Scan(&phase)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if phase == "apply" {
		s.wakeTidyRecovery()
		_, err = s.o.DB.ExecContext(ctx, "UPDATE livetv_cleanup_job SET until_ms=0 WHERE holder=?", token)
		return err
	}
	for {
		done, err := s.reclaimTidyPage(ctx, token)
		if err != nil || done {
			return err
		}
	}
}
func (s *Service) reclaimTidyPage(ctx context.Context, token string) (bool, error) {
	tx, err := s.beginOwnerGroupWrite(ctx)
	if err != nil {
		return false, err
	}
	defer journalTiming(ctx)()
	defer tx.Rollback()
	if err = s.renewTidy(ctx, tx, token); err != nil {
		return false, err
	}
	r, err := tx.ExecContext(ctx, "DELETE FROM livetv_cleanup_rows WHERE channel_id IN (SELECT channel_id FROM livetv_cleanup_rows LIMIT 256)")
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, err
	}
	if n < 256 {
		if err = tidyOne(tx.ExecContext(ctx, "DELETE FROM livetv_cleanup_job WHERE holder=?", token)); err != nil {
			return false, err
		}
	}
	return n < 256, tx.Commit()
}
func (s *Service) wakeTidyRecovery() {
	select {
	case s.tidyWake <- struct{}{}:
	default:
	}
}
func (s *Service) resumeTidy(ctx context.Context) error {
	p, err := readTidyPolicy(ctx, s.o.DB)
	if err != nil {
		return err
	}
	if p.Pending == nil {
		if p.MembershipChange == "" || len(p.ownerRules()) == 0 {
			return nil
		}
		_, err = s.runTidy(ctx, tidyRequest{Action: "clean", Groups: p.ownerRules(), membershipChange: p.MembershipChange}, true, false)
		return err
	}
	if p.Pending.Phase == "apply" {
		_, err = s.runTidy(ctx, p.Pending.Request, true, true)
		return err
	}
	token := randomID()
	if err = s.claimTidy(ctx, token, p.Pending); err != nil {
		return err
	}
	return s.finishTidy(store.WithSQLiteBackgroundWriter(ctx), token)
}
func (s *Service) tidyRecoveryLoop() {
	defer s.wg.Done()
	ctx := s.serviceContext()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.tidyWake:
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			if s.WorkAllowed() && s.resumeTidy(ctx) == nil {
				break
			}
		}
	}
}
