package subtitles

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

// PreparedTrackSource identifies a concrete copy, including the file revision
// when it has already opened. Neither field is a client-supplied URL.
type PreparedTrackSource struct {
	ReleaseID, Revision string
}

type preparedTrackLookupKey struct {
	title              core.RatingKey
	copy, lang, prefs  string
	providerGeneration uint64
}

type preparedTrackLookup struct {
	done      chan struct{}
	until     time.Time
	candidate *Candidate
}

type preparedTrackOffer struct {
	key    preparedTrackLookupKey
	viewer int64
	source PreparedTrackSource
	match  Candidate
	title  core.Title
	until  time.Time
}

type preparedTrackAttempt struct {
	playID, offerID string
}

type preparedTracks struct {
	mu       sync.Mutex
	lookups  map[preparedTrackLookupKey]*preparedTrackLookup
	offers   map[string]preparedTrackOffer
	attempts map[preparedTrackAttempt]time.Time
	workers  int
}

// IsPreparedTrack identifies a provider offer whose bytes are obtained only
// by the authenticated subtitle stream request.
func IsPreparedTrack(id string) bool { return core.IsPreparedSourceTrack(id) }

// PrepareTracks searches for missing preferred languages without fetching a
// subtitle file or reserving any download quota. A zero deadline makes the
// caller a cache reader after it has started or joined the bounded search.
func (s *Service) PrepareTracks(ctx context.Context, start func(func(context.Context)) bool, budget *AutomaticBudget, p AutomaticPlayback, src PreparedTrackSource, deadline time.Time) []core.StreamInfo {
	if s == nil || s.dir == "" || ctx.Err() != nil || p.Title == nil || !s.Enabled() || start == nil {
		return nil
	}
	copyID := src.ReleaseID
	if copyID == "" {
		copyID = src.Revision
	}
	if copyID == "" {
		return nil
	}
	langs := NeededAutomaticLanguages(p)
	if len(langs) == 0 {
		return nil
	}
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	var tracks []core.StreamInfo
	for _, lang := range langs {
		key := preparedTrackLookupKey{p.Title.Key, copyID, lang, prefSig(p.Preferences), s.preparedProviderGeneration()}
		lookup := s.prepareTrackLookup(start, budget, p, key)
		if lookup == nil {
			continue
		}
		if deadline.IsZero() {
			select {
			case <-lookup.done:
			default:
				continue
			}
		} else {
			select {
			case <-lookup.done:
			case <-ctx.Done():
				return tracks
			}
		}
		if lookup.candidate != nil && ctx.Err() == nil {
			if track, ok := s.preparedTrack(key, lookup, p.Title, p.Viewer, src); ok {
				tracks = append(tracks, track)
			}
		}
	}
	return tracks
}

func (s *Service) preparedProviderGeneration() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.configGeneration
}

func (s *Service) prepareTrackLookup(start func(func(context.Context)) bool, budget *AutomaticBudget, p AutomaticPlayback, key preparedTrackLookupKey) *preparedTrackLookup {
	t := &s.prepared
	now := s.now()
	t.mu.Lock()
	if lookup := t.lookups[key]; lookup != nil && (lookup.until.IsZero() || now.Before(lookup.until)) {
		t.mu.Unlock()
		return lookup
	}
	if t.workers >= 4 {
		t.mu.Unlock()
		return nil
	}
	if t.lookups == nil {
		t.lookups = make(map[preparedTrackLookupKey]*preparedTrackLookup)
	}
	if len(t.lookups) >= maxOffers {
		for k, lookup := range t.lookups {
			if !lookup.until.IsZero() && !now.Before(lookup.until) {
				delete(t.lookups, k)
			}
		}
		if len(t.lookups) >= maxOffers {
			t.mu.Unlock()
			return nil
		}
	}
	lookup := &preparedTrackLookup{done: make(chan struct{})}
	t.lookups[key] = lookup
	t.workers++
	t.mu.Unlock()
	title := *p.Title
	if !start(func(parent context.Context) {
		ctx, cancel := context.WithTimeout(context.WithValue(parent, automaticHTTPKey{}, budget), 15*time.Second)
		defer cancel()
		hash, size := s.lookupVideoHash(&title, p.Release)
		candidates, err := s.searchProviders(ctx, &title, key.lang, p.Release, hash, size)
		var candidate *Candidate
		ttl := offerTTL
		if err == nil && ctx.Err() == nil && s.preparedProviderGeneration() == key.providerGeneration {
			candidate, _ = automaticCandidate(p.Release, key.lang, p.Preferences, candidates)
		} else {
			ttl = 15 * time.Second // brief governor for provider errors, not a confirmed miss
		}
		t.mu.Lock()
		lookup.candidate, lookup.until = candidate, s.now().Add(ttl)
		t.workers--
		close(lookup.done)
		t.mu.Unlock()
	}) {
		t.mu.Lock()
		delete(t.lookups, key)
		t.workers--
		close(lookup.done)
		t.mu.Unlock()
	}
	return lookup
}

func (s *Service) preparedTrack(key preparedTrackLookupKey, lookup *preparedTrackLookup, title *core.Title, viewer int64, src PreparedTrackSource) (core.StreamInfo, bool) {
	match := *lookup.candidate
	raw, _ := json.Marshal([]any{key.title, key.copy, key.lang, key.prefs, key.providerGeneration, viewer, match.FileID, match.ProviderID})
	id := fmt.Sprintf("%s%x", core.PreparedSubtitleURLPrefix, sha256.Sum256(raw))
	t := &s.prepared
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.offers == nil {
		t.offers = make(map[string]preparedTrackOffer)
	}
	if len(t.offers) >= maxOffers {
		for id, offer := range t.offers {
			if !s.now().Before(offer.until) {
				delete(t.offers, id)
			}
		}
		if _, exists := t.offers[id]; !exists && len(t.offers) >= maxOffers {
			return core.StreamInfo{}, false
		}
	}
	t.offers[id] = preparedTrackOffer{key: key, viewer: viewer, source: src, match: match, title: *title, until: lookup.until}
	st := sidecarStream(0, match.languageMatch.actual, selection{ProviderTitle: match.Provider, ID: strings.TrimPrefix(id, URLPrefix), Release: match.Release, Forced: match.Forced, SDH: match.HearingImp})
	return st, true
}

// OpenPreparedTrack may be called only for a currently authorized playback.
// Failed download attempts produce a valid empty track and are never repeated
// by the same play. No download happens during PrepareTracks.
func (s *Service) OpenPreparedTrack(ctx context.Context, budget *AutomaticBudget, viewer int64, title core.RatingKey, playID string, src PreparedTrackSource, id, format string) (io.ReadCloser, string, error) {
	if playID == "" || !IsPreparedTrack(id) || (format != "vtt" && format != "srt") {
		return nil, "", core.ErrNotFound
	}
	t := &s.prepared
	now := s.now()
	gen := s.preparedProviderGeneration()
	t.mu.Lock()
	entry, ok := t.offers[id]
	sameRelease := src.ReleaseID != "" && src.ReleaseID == entry.source.ReleaseID
	sameRevision := src.Revision != "" && src.Revision == entry.source.Revision
	if !ok || entry.viewer != viewer || entry.key.title != title || (!sameRelease && !sameRevision) ||
		(entry.source.Revision != "" && src.Revision != "" && !sameRevision) || entry.key.providerGeneration != gen || !now.Before(entry.until) {
		t.mu.Unlock()
		return nil, "", core.ErrNotFound
	}
	fileID := cacheID(&core.Title{Key: title}, entry.match.languageMatch.actual, entry.match.FileID)
	attempt := preparedTrackAttempt{playID, id}
	_, tried := t.attempts[attempt]
	if !tried {
		if t.attempts == nil {
			t.attempts = make(map[preparedTrackAttempt]time.Time)
		}
		if len(t.attempts) >= maxOffers {
			for k, until := range t.attempts {
				if !now.Before(until) {
					delete(t.attempts, k)
				}
			}
		}
		if len(t.attempts) < maxOffers {
			t.attempts[attempt] = entry.until
		} else {
			tried = true
		}
	}
	t.mu.Unlock()
	if s.cached(fileID, "srt") && s.cached(fileID, "vtt") {
		return s.OpenFormatAtStart(fileID, format, src.ReleaseID)
	}
	if !tried && ctx.Err() == nil {
		ctx = context.WithValue(ctx, automaticHTTPKey{}, budget)
		if a, ok, err := budget.Begin(ctx, viewer, title, entry.key.lang, now); err == nil && ok {
			status := "error"
			if spent, err := budget.Spend(ctx, a, s.now(), entry.match.ProviderID == "opensubtitles"); err == nil && spent {
				if work, err := s.pickPluginSubtitle(ctx, &entry.title, entry.match); err == nil {
					if _, err = s.fetchAndCache(work, fileID, entry.match, title); err == nil {
						status = "attached"
					}
				}
			}
			_ = budget.Finish(ctx, a, status)
			if status == "attached" {
				return s.OpenFormatAtStart(fileID, format, src.ReleaseID)
			}
		}
	}
	if format == "vtt" {
		return io.NopCloser(strings.NewReader("WEBVTT\n\n")), format, nil
	}
	return io.NopCloser(strings.NewReader("")), format, nil
}
