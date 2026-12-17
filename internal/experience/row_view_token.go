package experience

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/lru"
)

const velaRowPrefix = "rv1."

type velaRowToken struct {
	Placement frontend.Placement
	View, Tab string
	Item      frontend.RatingKey
	Expires   int64
	RankedAt  time.Time
	RowTime   time.Time
	Digest    [32]byte
}

type rowViewCandidate struct {
	scope, payload        string
	rankedAt, rowRankedAt time.Time
}

func (s *RowViewService) useVelaRowTokens(protocol frontend.Protocol) bool {
	return protocol == "vela" && len(s.o.Receipts.opts.VelaRowKey) > 0
}

func velaRowDigest(snap RowViewSnapshot) [32]byte {
	snap.Situation.Now, snap.Row.Situation.Now = time.Time{}, time.Time{}
	data, _ := json.Marshal(snap)
	return sha256.Sum256(data)
}

func (s *RowViewService) rowTokenMAC(data []byte, req frontend.RowViewRequest) []byte {
	binding, _ := json.Marshal([]any{velaRowPrefix, req.Viewer.ID, req.Device.ID, req.Device.Language, req.Device.Platform, req.Device.Product, req.Device.DeviceName, req.Protocol})
	mac := hmac.New(sha256.New, s.o.Receipts.opts.VelaRowKey)
	_, _ = mac.Write(binding)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func (s *RowViewService) newVelaVisit(req frontend.RowViewRequest, scope string, candidates []rowViewCandidate) ([]frontend.RowView, error) {
	now := s.o.Now()
	expires := now.Add(s.o.TTL).UnixMilli()
	manifestExpiry := expires
	views := make([]frontend.RowView, 0, len(candidates))
	s.visitMu.Lock()
	defer s.visitMu.Unlock()
	if s.velaRows == nil {
		s.velaRows = lru.New(lru.Options[string, storedVisit]{MaxCost: 32 << 20, Cost: func(key string, row storedVisit) int64 {
			return int64(len(key) + len(row.payload))
		}})
		s.velaRowIDs = lru.New(lru.Options[string, string]{MaxEntries: 4096})
		s.velaManifests = lru.New(lru.Options[string, velaVisitManifest]{MaxEntries: 512})
	}
	for _, candidate := range candidates {
		var snap RowViewSnapshot
		if err := json.Unmarshal([]byte(candidate.payload), &snap); err != nil {
			return nil, err
		}
		digest := velaRowDigest(snap)
		key := candidate.scope + string(digest[:])
		// Even a forced refresh can rebuild identical snapshots. Since
		// these candidates were just validated, keep their signed visits
		// and receipts through their original expiry.
		row := storedVisit{}
		if id, ok := s.velaRowIDs.Get(key); ok {
			row, _ = s.velaRows.Get(id)
		}
		if row.expires <= now.UnixMilli() {
			token := velaRowToken{req.Placement, req.ViewID, req.Tab, req.Item, expires, snap.Situation.Now, snap.Row.Situation.Now, digest}
			data, err := json.Marshal(token)
			if err != nil {
				return nil, err
			}
			id := velaRowPrefix + base64.RawURLEncoding.EncodeToString(append(data, s.rowTokenMAC(data, req)...))
			row = storedVisit{ref: manifestRow{Snapshot: id}, expires: expires, payload: candidate.payload}
			s.velaRows.Add(id, row)
			s.velaRowIDs.Add(key, id)
		}
		manifestExpiry = min(manifestExpiry, row.expires)
		views = append(views, frontend.RowView{ExpiresAt: time.UnixMilli(row.expires), ID: row.ref.Snapshot, Key: snap.Row.ID, Title: snap.Row.Title, Kind: snap.Row.Kind, Purpose: snap.Row.Purpose, Layout: snap.Row.Layout, Rank: snap.Row.Rank})
	}
	if len(views) > 0 {
		s.velaManifests.Add(scope, velaVisitManifest{views, manifestExpiry})
	} else {
		s.velaManifests.Remove(scope)
	}
	return views, nil
}

type velaVisitManifest struct {
	views   []frontend.RowView
	expires int64
}

func (s *RowViewService) cachedVelaVisit(scope string) []frontend.RowView {
	s.visitMu.Lock()
	defer s.visitMu.Unlock()
	if s.velaManifests != nil {
		if entry, ok := s.velaManifests.Get(scope); ok && entry.expires > s.o.Now().UnixMilli() {
			for _, view := range entry.views {
				if !s.velaRows.Contains(view.ID) {
					return nil
				}
			}
			return entry.views
		}
	}
	return nil
}

func (s *RowViewService) cachedVelaRow(id string) (storedVisit, bool) {
	s.visitMu.Lock()
	defer s.visitMu.Unlock()
	if s.velaRows == nil {
		return storedVisit{}, false
	}
	row, ok := s.velaRows.Get(id)
	return row, ok && row.expires > s.o.Now().UnixMilli()
}

func (s *RowViewService) openVelaRow(id string, req frontend.RowViewRequest) (velaRowToken, bool) {
	var token velaRowToken
	if !s.useVelaRowTokens(req.Protocol) || len(id) > 2048 || !strings.HasPrefix(id, velaRowPrefix) {
		return token, false
	}
	wire, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(id, velaRowPrefix))
	if err != nil || len(wire) <= sha256.Size {
		return token, false
	}
	data, mac := wire[:len(wire)-sha256.Size], wire[len(wire)-sha256.Size:]
	if !hmac.Equal(mac, s.rowTokenMAC(data, req)) || json.Unmarshal(data, &token) != nil || token.Expires <= s.o.Now().UnixMilli() {
		return token, false
	}
	return token, true
}

// A row token is portable between nodes. After an eviction, rebuild its
// placement once and accept only the exact content named by the token.
func (s *RowViewService) loadVelaRow(ctx context.Context, id string, first frontend.RowViewPageRequest) (storedVisit, error) {
	req := frontend.RowViewRequest{Viewer: first.Viewer, Device: first.Device, Protocol: first.Protocol}
	token, ok := s.openVelaRow(id, req)
	if !ok {
		return storedVisit{}, ErrRowViewStale
	}
	if row, ok := s.cachedVelaRow(id); ok {
		return row, nil
	}
	req.Placement, req.ViewID, req.Tab, req.Item = token.Placement, token.View, token.Tab, token.Item
	views, err := s.ListRowViews(ctx, req)
	if err != nil {
		return storedVisit{}, err
	}
	for _, view := range views {
		candidate, ok := s.openVelaRow(view.ID, req)
		if !ok || candidate.Digest != token.Digest {
			continue
		}
		row, ok := s.cachedVelaRow(view.ID)
		if !ok {
			break
		}
		var snap RowViewSnapshot
		if err := json.Unmarshal([]byte(row.payload), &snap); err != nil {
			return storedVisit{}, err
		}
		snap.Situation.Now, snap.Row.Situation.Now = token.RankedAt, token.RowTime
		payload, err := json.Marshal(snap)
		if err != nil {
			return storedVisit{}, err
		}
		row = storedVisit{ref: manifestRow{Snapshot: id}, expires: token.Expires, payload: string(payload)}
		s.visitMu.Lock()
		s.velaRows.Add(id, row)
		s.visitMu.Unlock()
		return row, nil
	}
	return storedVisit{}, ErrRowViewStale
}
