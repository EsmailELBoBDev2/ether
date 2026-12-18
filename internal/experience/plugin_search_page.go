package experience

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/lru"
)

type pluginSearchPageKey struct {
	scope    [32]byte
	revision string
}

type pluginSearchPageEntry struct {
	items     []core.Title
	confident bool
	expires   time.Time
	bytes     int64
}

type pluginSearchPages struct {
	mu      sync.Mutex
	entries *lru.Cache[pluginSearchPageKey, pluginSearchPageEntry]
	walks   *lru.Cache[[32]byte, pluginSearchPageKey]
}

func (s *Service) exactPluginSearchPage(ctx context.Context, v *core.User, lib core.Library, query string, q frontend.ItemQuery) (frontend.SearchPage, bool, error) {
	// The authorization epoch belongs in the scope, independent of the
	// data revision. A continuation must never reuse an older policy.
	epoch := ""
	if s.d.PluginBrowsePolicyEpoch != nil {
		var err error
		epoch, err = s.d.PluginBrowsePolicyEpoch(ctx, v, lib.ID)
		if err != nil {
			return frontend.SearchPage{}, false, err
		}
	}
	whole := q
	whole.Offset, whole.Limit, whole.CountOnly = 0, -1, false
	whole.StartAt, whole.AdjacentTo, whole.After = 0, 0, 0
	var hidden []core.RatingKey
	if s.d.HiddenRecordingCopies != nil {
		keys, err := s.d.HiddenRecordingCopies(ctx, v.ID)
		if err != nil {
			return frontend.SearchPage{}, false, err
		}
		hidden = append(hidden, keys...)
		slices.Sort(hidden)
	}
	wire, err := json.Marshal(struct {
		Query                 frontend.ItemQuery
		HiddenRecordingCopies []core.RatingKey
	}{whole, hidden})
	if err != nil {
		return frontend.SearchPage{}, false, err
	}
	scope := sha256.Sum256([]byte(strconv.FormatInt(v.ID, 10) + "\x00" + strconv.FormatInt(int64(lib.ID), 10) +
		"\x00" + epoch + "\x00" + v.MaxContentRating + "\x00" + core.SearchClientFrom(ctx) + "\x00" + query + "\x00" + core.BrowseFilterKey(whole.Filter) + "\x00" + string(wire)))
	revision := s.pluginCursorScope(ctx, "plugin-search")
	key := pluginSearchPageKey{scope: scope, revision: revision}
	now := s.d.Now()
	cache := s.pluginSearchPages
	if cache == nil {
		cache = &pluginSearchPages{}
	}

	cache.mu.Lock()
	if cache.entries != nil {
		lookup := key
		if q.Offset > 0 {
			if pinned, ok := cache.walks.Get(scope); ok {
				lookup = pinned
			}
		}
		if hit, ok := cache.entries.Get(lookup); ok && now.Before(hit.expires) {
			cache.mu.Unlock()
			return slicePluginSearchWindow(query, hit, q)
		}
	}
	cache.mu.Unlock()

	ctx, cancel := frontend.SearchBudget(ctx)
	defer cancel()
	ctx, pending := core.WithSearchPending(ctx)
	page, confident, err := s.readPluginSearchWindow(ctx, v, lib, query, whole)
	if err != nil {
		return frontend.SearchPage{}, false, err
	}
	// A window is settled once, before slicing it. Its first-page contents
	// don't determine whether to join an in-flight live lookup.
	if pending.Pending() && pending.WaitLive(ctx, 250*time.Millisecond) && ctx.Err() == nil {
		if next, nextConfident, err := s.readPluginSearchWindow(ctx, v, lib, query, whole); err == nil && ctx.Err() == nil {
			page, confident = next, nextConfident
			key.revision = s.pluginCursorScope(ctx, "plugin-search")
		}
	}
	serialized, _ := json.Marshal(page.Page.Items)
	window := pluginSearchPageEntry{
		items: page.Page.Items, confident: confident, expires: now.Add(2 * time.Minute), bytes: int64(len(serialized)),
	}
	if key.revision != "" && len(serialized) > 0 && len(serialized) <= 16<<20 && !core.SearchWasSuperseded(ctx) {
		cache.mu.Lock()
		if cache.entries == nil {
			cache.entries = lru.New(lru.Options[pluginSearchPageKey, pluginSearchPageEntry]{
				MaxEntries: 128, MaxCost: 32 << 20,
				Cost: func(_ pluginSearchPageKey, entry pluginSearchPageEntry) int64 { return entry.bytes },
			})
			cache.walks = lru.New(lru.Options[[32]byte, pluginSearchPageKey]{MaxEntries: 128})
		}
		if hit, ok := cache.entries.Get(key); ok && now.Before(hit.expires) {
			window = hit
		} else {
			cache.entries.Add(key, window)
		}
		cache.walks.Add(scope, key)
		cache.mu.Unlock()
	}
	return slicePluginSearchWindow(query, window, q)
}

func slicePluginSearchWindow(query string, window pluginSearchPageEntry, q frontend.ItemQuery) (frontend.SearchPage, bool, error) {
	page := searchWindowPage(query, window.items, q, false, true)
	page.Page.Items = slices.Clone(page.Page.Items)
	if q.AdjacentTo != 0 || q.StartAt != 0 {
		var err error
		page.Page, err = slicePluginTitles(slices.Clone(window.items), q)
		return page, window.confident, err
	}
	return page, window.confident, nil
}
