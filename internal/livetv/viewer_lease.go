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
	l.enableTransfer.Do(func() { close(l.transferable) })
	return l.holder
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

// Check on the read side too. After a process pause the ticker may not have
// run yet. An expired guard never authorizes a read on its own.
func (l *loginLease) mayRead(ctx context.Context) bool {
	if l == nil {
		return true
	}
	if g := l.guard.Load(); g != nil && !time.Now().Before(g.until) {
		g.s.refreshViewerLogins(ctx, l)
		if !time.Now().Before(l.guard.Load().until) {
			return false
		}
	}
	return !l.lost.Load()
}

func (s *Service) watchViewerLogin(ctx context.Context, l *loginLease) {
	p := &s.loginPool
	p.mu.Lock()
	if p.viewers == nil {
		p.viewers = make(map[string]*loginLease)
	}
	p.viewers[l.holder] = l
	l.guard.Store(&viewerGuard{s, time.Now().Add(viewerFenceAfter)})
	if !p.running {
		p.running = true
		go s.renewViewerLogins(s.serviceContext())
	}
	p.mu.Unlock()
	<-ctx.Done()
	p.mu.Lock()
	delete(p.viewers, l.holder)
	if l.onLost != nil {
		l.onLost()
	}
	p.mu.Unlock()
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
	if expired != nil && (expired.lost.Load() || start.Before(expired.guard.Load().until)) {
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
	call, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	held, err := s.RenewViewerPlaces(call, s.o.Node, holders)
	cancel()
	confirmed := err == nil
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
		if confirmed && slices.Contains(held, holder) {
			l.until = start.Add(viewerFenceAfter)
			l.guard.Store(&viewerGuard{s, l.until})
		} else if confirmed || !time.Now().Before(l.guard.Load().until) {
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
	if node == "" || len(holders) == 0 {
		return nil, nil
	}
	expiry := "?"
	at := time.Now().Add(viewerSlotFor).UnixMilli()
	if store.DialectOf(s.o.DB) == store.Postgres {
		expiry = store.ClockMillisSQL(store.Postgres) + " + ?"
		at = viewerSlotFor.Milliseconds()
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
