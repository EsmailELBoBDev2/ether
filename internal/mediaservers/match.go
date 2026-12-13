package mediaservers

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type matched struct {
	Input          remoteItem
	Detail         providerIDs      `json:",omitempty"`
	DetailAt       int64            `json:",omitempty"`
	DetailVerified bool             `json:",omitempty"`
	Show           core.RatingKey   `json:",omitempty"`
	Keys           []core.RatingKey `json:",omitempty"`
	RetryAt        int64
}

var errInventoryChanged = errors.New("media server inventory changed during the scan")

func (s *Service) scanItems(ctx context.Context, v Server, access serverAccess, sizeHint int) (map[string]remoteItem, error) {
	items := make(map[string]remoteItem, sizeHint)
	kinds := []string{""}
	if v.Protocol == "silo" {
		kinds = []string{"movie", "series", "episode"}
	}
	var total *int
	seenIDs := make(map[string]struct{})
	for _, kind := range kinds {
		seenCursors := map[string]bool{}
		for offset, cursor := 0, ""; ; {
			p, err := s.page(ctx, v.Protocol, v.URL, access, kind, offset, cursor, pageSize)
			if err != nil {
				return nil, err
			}
			more := p.more
			if v.Protocol != "silo" {
				if p.total != nil {
					if total != nil && *total != *p.total {
						return nil, errInventoryChanged
					}
					total = p.total
				}
				for _, id := range p.rawIDs {
					if _, duplicate := seenIDs[id]; duplicate {
						return nil, ErrConnection
					}
					seenIDs[id] = struct{}{}
				}
				count := len(p.rawIDs)
				offset += count
				more = count >= pageSize
				if total != nil {
					if offset > *total || (count == 0 && offset < *total) {
						return nil, ErrConnection
					}
					more = offset < *total
				}
			}
			for _, item := range p.items {
				items[item.ID] = item
			}
			if !more {
				break
			}
			if v.Protocol == "silo" {
				if seenCursors[p.cursor] {
					return nil, ErrConnection
				}
				seenCursors[p.cursor] = true
				cursor = p.cursor
			}
		}
	}
	return items, nil
}

func (s *Service) scan(ctx context.Context, v Server, access serverAccess, previous map[string]matched) (map[string]matched, error) {
	items, err := s.scanItems(ctx, v, access, len(previous))
	if errors.Is(err, errInventoryChanged) {
		items, err = s.scanItems(ctx, v, access, len(previous))
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	next := make(map[string]matched, len(items))
	for id, item := range items {
		if item.Kind != "movie" && item.Kind != "series" {
			continue
		}
		old := previous[id]
		m, err := s.matchItem(ctx, v, access, item, 0, old, now, nil)
		if err != nil {
			return nil, err
		}
		next[id] = m
	}
	layouts := make(map[core.RatingKey]map[[2]int]core.RatingKey)
	for id, item := range items {
		if item.Kind != "episode" {
			continue
		}
		show := next[item.Series].Show
		old := previous[id]
		if old.Input == item && old.Show == show && old.RetryAt > now.Unix() {
			next[id] = old
			continue
		}
		layout, ok := layouts[show]
		if show != 0 && !ok {
			var err error
			layout, err = s.cat.EpisodeKeys(ctx, show)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return nil, err
			}
			layouts[show] = layout
		}
		m, err := s.matchItem(ctx, v, access, item, show, old, now, layout)
		if err != nil {
			return nil, err
		}
		next[id] = m
	}
	return next, nil
}

func (s *Service) matchItem(ctx context.Context, v Server, access serverAccess, item remoteItem, show core.RatingKey, old matched, now time.Time, layout map[[2]int]core.RatingKey) (matched, error) {
	if err := ctx.Err(); err != nil {
		return matched{}, err
	}
	needsDetail := v.Protocol == "silo" && item.Kind != "episode" && item.IDs == (providerIDs{})
	// Snapshots written before detail verification may contain another item's IDs.
	unverified := needsDetail && old.Detail != (providerIDs{}) && !old.DetailVerified
	if old.Input == item && (item.Kind != "episode" || old.Show == show) && old.RetryAt > now.Unix() && !unverified {
		return old, nil
	}
	m := matched{Input: item, Show: show}
	ids := item.IDs
	// Silo v2's catalog cards may omit provider IDs. Fetch details for movies
	// and series only, and reuse those details on subsequent scans.
	if needsDetail {
		if old.Input == item && old.DetailVerified && old.DetailAt > now.Unix() {
			m.Detail, m.DetailAt, m.DetailVerified = old.Detail, old.DetailAt, true
		} else {
			var detail siloItem
			err := s.read(ctx, v.Protocol, v.URL, access, "/api/v2/catalog/items/"+url.PathEscape(item.ID), nil, &detail)
			if err != nil && !errors.Is(err, errMissingEndpoint) {
				return matched{}, err
			}
			if err == nil && (detail.ID == "" || detail.ID == item.ID) &&
				(detail.Type == "" || strings.EqualFold(detail.Type, item.Kind)) {
				m.Detail = detail.ids()
				m.DetailVerified = m.Detail != (providerIDs{})
			}
		}
		ids = m.Detail
	}
	var err error
	switch item.Kind {
	case "movie":
		var key core.RatingKey
		key, err = s.matchIDs(ctx, ids, core.TypeMovie)
		if key != 0 {
			m.Keys = []core.RatingKey{key}
		}
	case "series":
		m.Show, err = s.matchIDs(ctx, ids, core.TypeShow)
	case "episode":
		if show != 0 && item.Season >= 0 && item.Episode > 0 && item.Episode <= 9999 {
			end := max(item.Episode, min(item.End, item.Episode+99, 9999))
			for episode := item.Episode; episode <= end; episode++ {
				if key := layout[[2]int{item.Season, episode}]; key.Kind() == core.KindEpisode {
					m.Keys = append(m.Keys, key)
				}
			}
		}
		if len(m.Keys) == 0 {
			var key core.RatingKey
			key, err = s.matchIDs(ctx, ids, core.TypeEpisode)
			if key != 0 && (show == 0 || key.Parent().Parent() == show) {
				m.Keys = []core.RatingKey{key}
			}
		}
	}
	if err != nil {
		return matched{}, err
	}
	retry := time.Hour
	if len(m.Keys) > 0 || (item.Kind == "series" && m.Show != 0) {
		retry = 24 * time.Hour
	}
	m.RetryAt = now.Add(retry).Unix()
	if m.DetailVerified {
		if m.DetailAt == 0 {
			m.DetailAt = m.RetryAt
		} else {
			m.DetailAt = min(m.DetailAt, m.RetryAt)
		}
	}
	return m, nil
}

func (s *Service) matchIDs(ctx context.Context, ids providerIDs, typ core.MediaType) (core.RatingKey, error) {
	var key core.RatingKey
	for i, id := range ids {
		if id == "" {
			continue
		}
		keys, err := s.cat.KeysByProviderID(ctx, providers[i], id, []core.MediaType{typ})
		if err != nil {
			return 0, err
		}
		if len(keys) != 1 {
			continue
		}
		if key != 0 && keys[0] != key {
			return 0, nil
		}
		key = keys[0]
	}
	return key, nil
}
