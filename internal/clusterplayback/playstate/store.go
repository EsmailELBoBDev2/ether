// Package playstate holds the full-server coordinator's sealed binding.
// The coordinator and the session broker both use it, without a dependency
// from the broker on the encoder runtime.
package playstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

var ErrDenied = errors.New("clusterplayback: denied")
var ErrPending = errors.New("clusterplayback: responsibility pending")
var now = store.ClockMillisSQL(store.Postgres)

const lease = 2 * time.Second
const idle = 10 * time.Minute

type PlayRecord struct {
	ID, Kind, Alias, Device, Node, Boot string
	Viewer, Epoch, Version              int64
	Expires                             time.Time
	Payload                             json.RawMessage
	Pending                             bool // another boot still has time on its lease at lookup
}

type Sealer interface {
	Seal(string, []byte) (string, error)
	Unseal(string, string) ([]byte, error)
}
type PlayStore struct {
	db              *sql.DB
	seal            Sealer
	node, boot      string
	enabled         atomic.Bool
	mu              sync.Mutex
	running, closed bool
	wake            uint64
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
}

func New(db *sql.DB, seal Sealer, node, boot string) *PlayStore {
	ctx, cancel := context.WithCancel(context.Background())
	return &PlayStore{db: db, seal: seal, node: node, boot: boot, ctx: ctx, cancel: cancel}
}
func (s *PlayStore) SetEnabled(v bool) { s.enabled.Store(v) }
func (s *PlayStore) Enabled() bool     { return s != nil && s.enabled.Load() }
func (s *PlayStore) Owns(p PlayRecord) bool {
	return s != nil && p.Node == s.node && p.Boot == s.boot && p.Epoch > 0
}
func (s *PlayStore) Close() {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

func (p PlayRecord) purpose() string {
	return fmt.Sprintf("play/%q/%q/%q/%d/%q/%d", p.Kind, p.ID, p.Alias, p.Viewer, p.Device, p.Version)
}

var active = " stopped=0 AND expires>" + now
var eligible = ` EXISTS(SELECT 1 FROM cluster_nodes WHERE id=? AND incarnation=? AND draining=0 AND last_seen>` + now + `-20000 AND CAST(caps AS jsonb)->>'playTakeover'='true')`

const cols = "kind,session,alias,viewer,device,node,boot,epoch,version,expires,binding"

func (s *PlayStore) read(row interface{ Scan(...any) error }) (PlayRecord, error) {
	var p PlayRecord
	var expires int64
	var sealed string
	var leased bool
	err := row.Scan(&p.Kind, &p.ID, &p.Alias, &p.Viewer, &p.Device, &p.Node, &p.Boot, &p.Epoch, &p.Version, &expires, &sealed, &leased)
	if errors.Is(err, sql.ErrNoRows) {
		return p, core.ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Pending = leased && !s.Owns(p)
	p.Expires = time.UnixMilli(expires)
	p.Payload, err = s.seal.Unseal(p.purpose(), sealed)
	return p, err
}

func (s *PlayStore) Lookup(ctx context.Context, kind, id string) (PlayRecord, error) {
	if id == "" {
		return PlayRecord{}, core.ErrNotFound
	}
	return s.read(s.db.QueryRowContext(ctx, "SELECT "+cols+",deadline>"+now+" FROM clusterplayback_plays WHERE kind=? AND (session=? OR alias=?) AND "+active, kind, id, id))
}

func (s *PlayStore) List(ctx context.Context, kind string, viewer int64, device string) ([]PlayRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+",deadline>"+now+" FROM clusterplayback_plays WHERE kind=? AND viewer=? AND (device=? OR CAST(? AS TEXT)='') AND "+active, kind, viewer, device, device)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlayRecord
	for rows.Next() {
		p, e := s.read(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PlayStore) Save(ctx context.Context, p PlayRecord) (PlayRecord, error) {
	if p.ID == "" || p.Kind == "" || p.Viewer <= 0 || len(p.Payload) > 512<<10 || !json.Valid(p.Payload) {
		return PlayRecord{}, ErrDenied
	}
	create := p.Epoch == 0
	if create {
		if !s.Enabled() {
			return PlayRecord{}, ErrDenied
		}
		p.Node, p.Boot, p.Epoch, p.Version = s.node, s.boot, 1, 0
	} else if !s.Owns(p) {
		return PlayRecord{}, ErrDenied
	}
	p.Version++
	sealed, err := s.seal.Seal(p.purpose(), p.Payload)
	if err != nil {
		return PlayRecord{}, err
	}
	var expires int64
	if create {
		err = s.db.QueryRowContext(ctx, `INSERT INTO clusterplayback_plays (`+cols+`,deadline)
 SELECT CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS BIGINT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT),1,1,`+now+`+?,CAST(? AS TEXT),`+now+`+? WHERE`+eligible+` ON CONFLICT DO NOTHING RETURNING expires`, p.Kind, p.ID, p.Alias, p.Viewer, p.Device, p.Node, p.Boot, idle.Milliseconds(), sealed, lease.Milliseconds(), s.node, s.boot).Scan(&expires)
	} else {
		err = s.db.QueryRowContext(ctx, `UPDATE clusterplayback_plays SET version=version+1,alias=?,binding=?,expires=`+now+`+? WHERE kind=? AND session=? AND viewer=? AND device=? AND node=? AND boot=? AND epoch=? AND version=? AND deadline>`+now+" AND "+active+" RETURNING expires", p.Alias, sealed, idle.Milliseconds(), p.Kind, p.ID, p.Viewer, p.Device, s.node, s.boot, p.Epoch, p.Version-1).Scan(&expires)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return PlayRecord{}, ErrDenied
	}
	if err != nil {
		return PlayRecord{}, err
	}
	p.Expires = time.UnixMilli(expires)
	if create {
		s.renew()
	}
	return p, nil
}

// Claim changes the owner and the public directory in one transaction.
// An unresponsive peer is not evidence that its lease has ended.
func (s *PlayStore) Claim(ctx context.Context, p PlayRecord) (PlayRecord, error) {
	if s.Owns(p) && s.Current(ctx, p) {
		return p, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PlayRecord{}, err
	}
	defer tx.Rollback()
	got, err := s.read(tx.QueryRowContext(ctx, `UPDATE clusterplayback_plays SET node=?,boot=?,epoch=epoch+1,deadline=`+now+`+? WHERE kind=? AND session=? AND epoch=? AND version=? AND deadline<=`+now+" AND "+active+" AND "+eligible+" RETURNING "+cols+",false", s.node, s.boot, lease.Milliseconds(), p.Kind, p.ID, p.Epoch, p.Version, s.node, s.boot))
	if errors.Is(err, core.ErrNotFound) {
		tx.Rollback()
		cur, e := s.Lookup(ctx, p.Kind, p.ID)
		if e != nil {
			return PlayRecord{}, e
		}
		if cur.Pending {
			return PlayRecord{}, ErrPending
		}
		return PlayRecord{}, ErrDenied
	}
	if err != nil {
		return PlayRecord{}, err
	}
	id := got.ID
	if got.Kind == "live" {
		id = got.Alias
	}
	if id != "" {
		result, e := tx.ExecContext(ctx, `UPDATE plex_sessions SET node_id=?,updated_at=`+now+` WHERE id=? AND node_id=? AND user_id=? AND active=1`, s.node, id, p.Node, got.Viewer)
		if e != nil {
			return PlayRecord{}, e
		}
		if n, _ := result.RowsAffected(); n == 0 && got.Kind != "live" {
			return PlayRecord{}, core.ErrNotFound
		}
	}
	if err = tx.Commit(); err != nil {
		return PlayRecord{}, err
	}
	s.renew()
	return got, nil
}

func (s *PlayStore) Current(ctx context.Context, p PlayRecord) bool {
	if !s.Owns(p) {
		return false
	}
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM clusterplayback_plays WHERE kind=? AND session=? AND node=? AND boot=? AND epoch=? AND deadline>`+now+" AND "+active+")", p.Kind, p.ID, s.node, s.boot, p.Epoch).Scan(&ok)
	return err == nil && ok
}

func (s *PlayStore) Stop(ctx context.Context, p PlayRecord) error {
	res, err := s.db.ExecContext(ctx, `UPDATE clusterplayback_plays SET stopped=1,binding='',deadline=0,expires=`+now+`+86400000 WHERE kind=? AND session=? AND epoch=? AND version=? AND stopped=0`, p.Kind, p.ID, p.Epoch, p.Version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrDenied
	}
	return nil
}

// One batched renewal per boot while it owns plays. Never renew an
// expired lease. A paused process must win a fresh epoch before writing.
func (s *PlayStore) renew() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wake++
	if s.running || s.closed {
		return
	}
	s.running = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(lease / 4)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
			}
			s.mu.Lock()
			w := s.wake
			s.mu.Unlock()
			res, err := s.db.ExecContext(s.ctx, `UPDATE clusterplayback_plays SET deadline=`+now+`+? WHERE node=? AND boot=? AND deadline>`+now+" AND "+active+" AND "+eligible, lease.Milliseconds(), s.node, s.boot, s.node, s.boot)
			if err != nil {
				continue
			}
			if n, _ := res.RowsAffected(); n == 0 {
				s.mu.Lock()
				if w == s.wake {
					s.running = false
					s.mu.Unlock()
					return
				}
				s.mu.Unlock()
			}
		}
	}()
}

// Wait covers an early request that beat lease expiry. A new renewal means
// the original owner is still serving and the caller should forward.
func (s *PlayStore) Wait(ctx context.Context, p PlayRecord) (PlayRecord, error) {
	if !p.Pending {
		return p, nil
	}
	tick := time.NewTicker(60 * time.Millisecond)
	defer tick.Stop()
	end := time.Now().Add(lease + 100*time.Millisecond)
	for p.Pending && time.Now().Before(end) {
		select {
		case <-ctx.Done():
			return PlayRecord{}, ctx.Err()
		case <-tick.C:
		}
		var held bool
		err := s.db.QueryRowContext(ctx, "SELECT deadline>"+now+" FROM clusterplayback_plays WHERE kind=? AND session=? AND epoch=? AND version=? AND "+active, p.Kind, p.ID, p.Epoch, p.Version).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return PlayRecord{}, ErrDenied
		}
		if err != nil {
			return PlayRecord{}, err
		}
		p.Pending = held
	}
	return p, nil
}
