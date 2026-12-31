package livetv

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

// ViewerLogin returns only the opaque claim on the line. A login shared by
// several viewers has one claim and participates in the server batch once.
func (s *Service) ViewerLogin(id string) string {
	s.mu.Lock()
	ss := s.sessions[id]
	s.mu.Unlock()
	if ss == nil || ss.recorder != nil {
		return ""
	}
	ss.mu.Lock()
	input := ss.servingProviderLocked()
	ss.mu.Unlock()
	if input == nil {
		return ""
	}
	l := input.active.lease
	if l == nil || l.transferable == nil || l.lost.Load() {
		return ""
	}
	if s.transferViewerPlaces() {
		l.enableTransfer.Do(func() { close(l.transferable) })
	}
	return l.holder
}

// A recorder can join an existing relay or a broadcast without taking a
// second grant. Keep the original lease policy while it can share inputs.
func (s *Service) transferViewerPlaces() bool {
	// Use one membership sample. The placement poll can still say
	// "alone" for five seconds after the capable peer has joined.
	if s.o.Transferable != nil && !s.o.Transferable() || s.o.Transferable == nil && s.alone() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if ss.recorder != nil {
			return false
		}
	}
	return true
}

// RetireViewerLogin only matches the original random holder, never a reused
// slot. The caller has confirmed the worker boot has ended.
func (s *Service) RetireViewerLogin(ctx context.Context, node, holder string) error {
	if node == "" || holderNode(holder) != node {
		return nil
	}
	_, err := s.o.DB.ExecContext(ctx, "DELETE FROM livetv_login_slots WHERE holder=?", holder)
	return err
}

type viewerGuard struct {
	s     *Service
	until time.Time
}

func (g *viewerGuard) valid(now time.Time) bool {
	return g == nil || now.Before(g.until) && now.Round(0).Before(g.until.Round(0))
}

// Check on the read side too. After a process pause the ticker may not have
// run yet. An expired guard never authorizes a read on its own.
func (l *loginLease) mayRead(ctx context.Context) bool {
	if l == nil {
		return true
	}
	if g := l.guard.Load(); !g.valid(time.Now()) {
		g.s.refreshViewerLogins(ctx, l)
		if !l.guard.Load().valid(time.Now()) {
			return false
		}
	}
	return !l.lost.Load()
}

func (s *Service) watchViewerLogin(ctx context.Context, l *loginLease) bool {
	p := &s.loginPool
	p.mu.Lock()
	if p.viewers == nil {
		p.viewers = make(map[string]*loginLease)
	}
	p.viewers[l.holder] = l
	l.guard.Store(&viewerGuard{s, l.until})
	if !p.running {
		p.running = true
		go s.renewViewerLogins(s.serviceContext())
	}
	p.mu.Unlock()
	select {
	case <-l.ordinary:
		return true
	case <-ctx.Done():
	}
	p.mu.Lock()
	delete(p.viewers, l.holder)
	if l.onLost != nil && !l.lost.Load() {
		l.onLost()
	}
	p.mu.Unlock()
	return false
}

func (s *Service) renewViewerLogins(ctx context.Context) {
	ticker := time.NewTicker(viewerRenewEvery)
	defer ticker.Stop()
	for {
		s.refreshViewerLogins(ctx, nil)
		s.loginPool.mu.Lock()
		if len(s.loginPool.viewers) == 0 || ctx.Err() != nil {
			s.loginPool.running = false
			s.loginPool.mu.Unlock()
			return
		}
		s.loginPool.mu.Unlock()
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Service) refreshViewerLogins(ctx context.Context, expired *loginLease) {
	p := &s.loginPool
	p.batch.Lock()
	defer p.batch.Unlock()
	start := time.Now()
	if expired != nil && (expired.lost.Load() || expired.guard.Load().valid(start)) {
		return
	}
	p.mu.Lock()
	holders := make([]string, 0, len(p.viewers))
	for holder := range p.viewers {
		holders = append(holders, holder)
	}
	p.mu.Unlock()
	if len(holders) == 0 || ctx.Err() != nil {
		return
	}
	short := s.transferViewerPlaces()
	span := loginSlotFor
	if short {
		span = viewerSlotFor
	}
	call, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	held, err := s.renewViewerPlaces(call, s.o.Node, holders, span)
	cancel()
	confirmed := err == nil
	if !confirmed {
		held = nil
	}
	if !confirmed && s.o.AskRenewal != nil {
		call, cancel = context.WithTimeout(ctx, 900*time.Millisecond)
		held, confirmed = s.o.AskRenewal(call, holders)
		cancel()
	}
	if ctx.Err() != nil {
		return
	}
	var lost []*loginLease
	p.mu.Lock()
	for _, holder := range holders {
		l := p.viewers[holder]
		if l == nil {
			continue
		}
		// A unanimous promise covers a continuous outage only. Once the
		// guard has lapsed (including a process freeze), require a DB
		// answer from this server or a peer before allowing another read.
		if !short && err == nil && slices.Contains(held, holder) {
			// Only the successful long write permits the old cadence.
			delete(p.viewers, holder)
			l.until = start.Add(loginSlotFor)
			l.guard.Store(nil)
			close(l.ordinary)
		} else if (confirmed || l.guard.Load().valid(time.Now())) && slices.Contains(held, holder) {
			l.until = start.Add(viewerFenceAfter)
			l.guard.Store(&viewerGuard{s, l.until})
		} else if confirmed || !l.guard.Load().valid(time.Now()) {
			delete(p.viewers, holder)
			l.lost.Store(true)
			lost = append(lost, l)
		}
	}
	p.mu.Unlock()
	for _, l := range lost {
		s.fenceLogin(l)
	}
}

// RenewViewerPlaces extends only the exact claims this server (or the
// requesting peer) still holds. The database clock determines reuse.
func (s *Service) RenewViewerPlaces(ctx context.Context, node string, holders []string) ([]string, error) {
	return s.renewViewerPlaces(ctx, node, holders, viewerSlotFor)
}

func (s *Service) renewViewerPlaces(ctx context.Context, node string, holders []string, span time.Duration) ([]string, error) {
	if node == "" || len(holders) == 0 {
		return nil, nil
	}
	expiry := "?"
	at := time.Now().Add(span).UnixMilli()
	if store.DialectOf(s.o.DB) == store.Postgres {
		expiry = store.ClockMillisSQL(store.Postgres) + " + ?"
		at = span.Milliseconds()
	}
	args := []any{at}
	for _, holder := range holders {
		if holderNode(holder) == node {
			args = append(args, holder)
		}
	}
	if len(args) == 1 {
		return nil, nil
	}
	rows, err := s.o.DB.QueryContext(ctx, "UPDATE livetv_login_slots SET until_ms="+expiry+" WHERE holder IN ("+store.Placeholders(len(args)-1)+") RETURNING holder", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var holder string
		if err := rows.Scan(&holder); err != nil {
			return nil, err
		}
		held = append(held, holder)
	}
	return held, rows.Err()
}

type guardedProviderBody struct {
	io.ReadCloser
	ctx context.Context
	l   *loginLease
}

func (l *loginLease) guardBody(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	if l == nil || l.transferable == nil {
		return body
	}
	return guardedProviderBody{body, ctx, l}
}

func (b guardedProviderBody) Read(data []byte) (int, error) {
	if !b.l.mayRead(b.ctx) {
		b.Close()
		return 0, ErrProviderBusy
	}
	return b.ReadCloser.Read(data)
}
