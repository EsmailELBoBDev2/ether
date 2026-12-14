package debrid

import (
	"context"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/store"
)

const maxStoredPayloadBytes = 32 << 10

type payloadWrite struct {
	raw                 string
	at                  int64
	provider, torrentID string // a canceled trial only invalidates its own payload
}

func (p payloadWrite) removes(stored Payload) bool {
	return p.raw == "" && stored.Provider == p.provider && stored.TorrentID == p.torrentID
}

func (w *verdictWriter) payload(key string) (payloadWrite, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p := w.payloads[key]; p != nil {
		return *p, true
	}
	return payloadWrite{}, false
}

func (w *verdictWriter) enqueuePayload(s *Service, key string, p payloadWrite) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if key == "" || w.closed || (len(w.payloads) >= 64 && w.payloads[key] == nil) {
		return
	}
	if p.raw == "" {
		if prev := w.payloads[key]; prev != nil && prev.raw != "" {
			if stored, err := DecodePayload([]byte(prev.raw)); err == nil && !p.removes(stored) {
				return
			}
		}
	}
	if w.payloads == nil {
		w.payloads = make(map[string]*payloadWrite)
	}
	w.payloads[key] = &p
	w.startLocked(s)
}

func (w *verdictWriter) flushPayloads(s *Service, batch map[string]*payloadWrite) {
	if len(batch) == 0 {
		return
	}
	var values []string
	var args []any
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if done, err := store.BackgroundWrite(ctx, s.db); err == nil {
		defer done()
		for key, p := range batch {
			if p.raw == "" {
				s.removeTrialPayload(ctx, key, *p)
				continue
			}
			values = append(values, "(?,?,?)")
			args = append(args, key, p.raw, p.at)
		}
		if len(values) > 0 {
			_, err := s.db.ExecContext(ctx, `INSERT INTO debrid_payloads (release_key,payload,updated_at) VALUES `+strings.Join(values, ",")+`
ON CONFLICT (release_key) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at
WHERE debrid_payloads.updated_at <= excluded.updated_at`, args...)
			if err != nil {
				s.log.Debug("debrid: save payloads", "err", err)
			}
		}
	}
	w.mu.Lock()
	for key, p := range batch {
		if w.payloads[key] == p {
			delete(w.payloads, key)
		}
	}
	w.mu.Unlock()
}

func (s *Service) removeTrialPayload(ctx context.Context, key string, trial payloadWrite) {
	var raw string
	if s.db.QueryRowContext(ctx, "SELECT payload FROM debrid_payloads WHERE release_key = ?", key).Scan(&raw) != nil {
		return
	}
	if p, err := DecodePayload([]byte(raw)); err == nil && trial.removes(p) {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM debrid_payloads WHERE release_key = ? AND payload = ?", key, raw)
	}
}
