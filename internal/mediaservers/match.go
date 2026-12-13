package mediaservers

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

type matched struct {
	Input         remoteItem
	Detail        providerIDs      `json:",omitempty"`
	DetailAt      int64            `json:",omitempty"`
	Show          core.RatingKey   `json:",omitempty"`
	Keys          []core.RatingKey `json:",omitempty"`
	LayoutVersion uint64           `json:",omitempty"`
	RetryAt       int64
}

func (s *Service) scan(ctx context.Context, v Server, access serverAccess, previous map[string]matched, forceRematch bool) (map[string]matched, error) {
	items := make(map[string]remoteItem, len(previous))
	kinds := []string{""}
	if v.Protocol == "silo" {
		kinds = []string{"movie", "series", "episode"}
	}
	for _, kind := range kinds {
		seen := map[string]bool{}
		for offset, cursor := 0, ""; ; {
			p, err := s.page(ctx, v.Protocol, v.URL, access, kind, offset, cursor, pageSize)
			if err != nil {
				return nil, err
			}
			for _, item := range p.items {
				items[item.ID] = item
			}
			if !p.more {
				break
			}
			if seen[p.cursor] {
				return nil, ErrConnection
			}
			seen[p.cursor] = true
			if v.Protocol == "silo" {
				cursor = p.cursor
			} else {
				next, err := strconv.Atoi(p.cursor)
				if err != nil || next <= offset {
					return nil, ErrConnection
				}
				offset = next
			}
		}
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
	shows := make(map[core.RatingKey]struct{})
	for _, item := range items {
		if show := next[item.Series].Show; item.Kind == "episode" && show != 0 {
			shows[show] = struct{}{}
		}
	}
	versions, err := s.cat.StepAsideEpisodeVersions(ctx, slices.Collect(maps.Keys(shows)))
	if err != nil {
		return nil, err
	}
	layouts := make(map[core.RatingKey]map[[2]int]core.RatingKey)
	for id, item := range items {
		if item.Kind != "episode" {
			continue
		}
		show := next[item.Series].Show
		old := previous[id]
		// Provider IDs can change in the catalogue independently of this
		// show, so only reuse coordinate-only matches.
		if !forceRematch && show != 0 && item.IDs == (providerIDs{}) &&
			old.Input == item && old.Show == show && old.LayoutVersion == versions[show]+1 && old.RetryAt > now.Unix() {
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
		// Zero marks a snapshot written before layout validation was required.
		m.LayoutVersion = versions[show] + 1
		next[id] = m
	}
	return next, nil
}

func (s *Service) matchItem(ctx context.Context, v Server, access serverAccess, item remoteItem, show core.RatingKey, old matched, now time.Time, layout map[[2]int]core.RatingKey) (matched, error) {
	if err := ctx.Err(); err != nil {
		return matched{}, err
	}
	m := matched{Input: item, Show: show}
	ids := item.IDs
	// Silo v2's catalog cards may omit provider IDs. Fetch details for movies
	// and series only, and reuse those details on subsequent scans.
	if v.Protocol == "silo" && item.Kind != "episode" && ids == (providerIDs{}) {
		m.Detail, m.DetailAt = old.Detail, old.DetailAt
		if old.Input != item || m.DetailAt <= now.Unix() {
			var detail siloItem
			err := s.read(ctx, v.Protocol, v.URL, access, "/api/v2/catalog/items/"+url.PathEscape(item.ID), nil, &detail)
			if err != nil && !errors.Is(err, errMissingEndpoint) {
				return matched{}, err
			}
			m.Detail, m.DetailAt = detail.ids(), now.Add(24*time.Hour).Unix()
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
		return s.matchEpisode(ctx, m, now, layout)
	}
	return m, err
}

func (s *Service) matchEpisode(ctx context.Context, m matched, now time.Time, layout map[[2]int]core.RatingKey) (matched, error) {
	item := m.Input
	m.RetryAt = now.Add(time.Hour).Unix()
	end := max(item.Episode, min(item.End, item.Episode+99, 9999))
	if m.Show != 0 && item.Season >= 0 && item.Episode > 0 && item.Episode <= 9999 {
		for episode := item.Episode; episode <= end; episode++ {
			if key := layout[[2]int{item.Season, episode}]; key.Kind() == core.KindEpisode {
				m.Keys = append(m.Keys, key)
			}
		}
	}
	key, outcome, err := s.providerMatch(ctx, item.IDs, core.TypeEpisode)
	if err != nil {
		return matched{}, err
	}
	switch outcome {
	case core.CandidatesMissing:
		// With no local identifier evidence, the selected layout is authoritative.
	case core.CandidatesUnique:
		if key.Kind() != core.KindEpisode {
			m.Keys = nil
			break
		}
		show, _, _, _, err := store.ChildCoordinates(ctx, s.db, key)
		if err != nil {
			return matched{}, err
		}
		switch {
		case show == 0 || m.Show != 0 && m.Show != show:
			m.Keys = nil
		case len(m.Keys) == 0:
			m.Show, m.Keys = show, []core.RatingKey{key}
		case !slices.Contains(m.Keys, key):
			m.Keys = nil
		}
	default:
		m.Keys = nil
	}
	if len(m.Keys) > 0 && len(m.Keys) == end-item.Episode+1 {
		m.RetryAt = now.Add(24 * time.Hour).Unix()
	}
	return m, nil
}

func (s *Service) matchIDs(ctx context.Context, ids providerIDs, typ core.MediaType) (core.RatingKey, error) {
	key, _, err := s.providerMatch(ctx, ids, typ)
	return key, err
}

func (s *Service) providerMatch(ctx context.Context, ids providerIDs, typ core.MediaType) (core.RatingKey, core.CandidateOutcome, error) {
	var sets [len(providers)][]core.RatingKey
	for i, id := range ids {
		if id == "" {
			continue
		}
		keys, err := s.cat.KeysByProviderID(ctx, providers[i], id, []core.MediaType{typ})
		if err != nil {
			return 0, core.CandidatesMissing, err
		}
		sets[i] = keys
	}
	key, outcome := core.IntersectProviderCandidates(sets[:]...)
	return key, outcome, nil
}
