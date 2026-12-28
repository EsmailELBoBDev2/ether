// Package mediacheck keeps one complete set of answers on a running play.
package mediacheck

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

type Keeper struct {
	Down, Alone func() bool
	Now         func() time.Time
	Window      time.Duration
	// Reach asks the database for a sign of life.
	Reach func(context.Context) error
}
type Play struct {
	mu   sync.Mutex
	last answers
}
type answers struct {
	key    [32]byte
	epoch  uint64
	at     time.Time
	values map[any]any
}
type piece struct {
	*Keeper
	mu                                sync.Mutex
	play                              *Play
	old, next                         answers
	deadline                          func() time.Time
	remote, borrowed, missing, denied bool
}
type answer[T any] struct {
	value T
	err   error
}
type mark struct{}

func current(ctx context.Context) *piece { p, _ := ctx.Value(mark{}).(*piece); return p }
func Silent(ctx context.Context) bool {
	p := current(ctx)
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.borrowed || p.Down()
}
func Remote(ctx context.Context, fallback bool) bool {
	if p := current(ctx); Silent(ctx) {
		return p.remote
	}
	return fallback
}
func Marked(ctx context.Context) bool { return current(ctx) != nil }
func (s *Play) Forget() {
	if s != nil {
		s.mu.Lock()
		s.last = answers{epoch: s.last.epoch + 1}
		s.mu.Unlock()
	}
}
func (p *piece) usable() bool {
	return p.old.values != nil && p.old.key == p.next.key && (p.Now().Sub(p.old.at) < p.Window || p.Down() && p.Alone())
}

func Ask[T any](ctx context.Context, question any, read func(context.Context) (T, error)) (T, error) {
	p := current(ctx)
	if p == nil {
		return read(ctx)
	}
	var v T
	err := sql.ErrConnDone
	kept, ok := p.old.values[question].(answer[T])
	if !p.Down() {
		q := ctx
		if p.usable() {
			var cancel context.CancelFunc
			q, cancel = context.WithDeadline(ctx, p.deadline())
			defer cancel()
		}
		v, err = read(q)
		// Many checks say no where they could not read. So a refusal that this
		// play has not kept yet counts only from a database that answers.
		if kept.err == nil && p.Reach != nil && err != nil && !store.IsTemporary(err) {
			if p.Reach(q) != nil {
				err = sql.ErrConnDone
			} else {
				v, err = read(q)
			}
		}
		if err != nil && q.Err() != nil {
			err = q.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil {
		return v, ctx.Err()
	}
	if store.IsTemporary(err) {
		if ok && p.usable() {
			p.borrowed = true
			return kept.value, kept.err
		}
		p.missing = true
	} else {
		// A later surface can succeed after an earlier one refused.
		p.next.values[question] = answer[T]{v, err}
		p.denied = p.denied || err != nil
	}
	return v, err
}

func Check(ctx context.Context, question any, read func(context.Context) error) error {
	_, err := Ask(ctx, question, func(c context.Context) (bool, error) { return true, read(c) })
	return err
}

func (k *Keeper) begin(s *Play, key [32]byte, remote bool) *piece {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &piece{
		Keeper: k, play: s, old: s.last, remote: remote,
		next:     answers{key: key, epoch: s.last.epoch, values: map[any]any{}},
		deadline: sync.OnceValue(func() time.Time { return time.Now().Add(4 * time.Second) }),
	}
}

// Recheck gives a transfer heartbeat its own deadline. A heartbeat alone
// cannot publish a new set of answers for the next request.
func Recheck(ctx context.Context, check func(context.Context) error) error {
	p := current(ctx)
	q := p.begin(p.play, p.next.key, p.remote)
	if q.old.epoch != p.next.epoch && Silent(ctx) {
		return sql.ErrConnDone
	}
	err := check(context.WithValue(ctx, mark{}, q))
	if err != nil && ctx.Err() == nil && q.denied && q.old.key == p.next.key {
		p.play.Forget()
	}
	return err
}

type response struct {
	http.ResponseWriter
	p             *piece
	ctx           context.Context
	sent, blocked bool
}

func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) Flush() {
	w.WriteHeader(200)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *response) ReadFrom(r io.Reader) (int64, error) {
	w.WriteHeader(http.StatusOK)
	if w.blocked {
		return 0, context.Canceled
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(w.ResponseWriter, r)
}
func (w *response) Write(b []byte) (int, error) {
	w.WriteHeader(200)
	if w.blocked {
		return 0, context.Canceled
	}
	return w.ResponseWriter.Write(b)
}
func (w *response) WriteHeader(status int) {
	if w.sent {
		return
	}
	w.sent = true
	p := w.p
	if w.ctx.Err() != nil {
		w.blocked = true
		return
	}
	p.mu.Lock()
	p.play.mu.Lock()
	a := p.play.last
	refused := status >= 400
	complete := !p.borrowed && !p.missing && len(p.next.values) > 0
	changed := a.epoch != p.next.epoch
	switch {
	case refused && p.denied:
		if a.key == p.next.key {
			p.play.last = answers{epoch: a.epoch + 1}
		}
	case refused && p.missing, p.borrowed && (changed || !p.usable()):
		w.blocked = true
		w.Header().Set("Retry-After", "2")
		status = http.StatusServiceUnavailable
	case status >= 200 && status < 300 && !changed && complete:
		p.next.at = p.Now()
		p.play.last = p.next
		p.play.last.values = maps.Clone(p.next.values)
	}
	p.play.mu.Unlock()
	p.mu.Unlock()
	if w.blocked {
		w.Header().Del("Content-Length")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (k Keeper) Serve(next http.Handler, w http.ResponseWriter, r *http.Request, s *Play, credential string, remote bool) bool {
	if s == nil || credential == "" || Marked(r.Context()) || r.Method != "GET" && r.Method != "HEAD" {
		return false
	}
	p := k.begin(s, sha256.Sum256([]byte(credential)), remote)
	if k.Down() && !p.usable() {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(503)
		return true
	}
	next.ServeHTTP(&response{ResponseWriter: w, p: p, ctx: r.Context()}, r.WithContext(context.WithValue(r.Context(), mark{}, p)))
	return true
}
