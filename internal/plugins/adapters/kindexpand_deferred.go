package adapters

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/pluginitems"
)

// maxDeferredExpansions bounds the container expansions waiting for a free
// background slot; the oldest waiting one gives way.
const maxDeferredExpansions = 64

type deferredExpansion struct {
	rec       pluginitems.KindRecord
	lib       core.Library
	container core.KindItem
	at        time.Time
}

type deferredExpansions struct {
	mu      sync.Mutex
	pending map[string]deferredExpansion
	blocked map[string]<-chan struct{}
}

// deferIfBlocked coalesces repeated background requests until admission changes.
func (c *KindCatalog) deferIfBlocked(key string, rec pluginitems.KindRecord, lib core.Library, container core.KindItem) bool {
	q := &c.expansionQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.blocked[rec.PluginID] == nil {
		return false
	}
	q.add(key, rec, lib, container)
	return true
}

func (q *deferredExpansions) add(key string, rec pluginitems.KindRecord, lib core.Library, container core.KindItem) {
	if q.pending == nil {
		q.pending = make(map[string]deferredExpansion)
	}
	if _, exists := q.pending[key]; exists {
		return
	}
	if len(q.pending) >= maxDeferredExpansions {
		oldest, at := "", time.Time{}
		for k, d := range q.pending {
			if oldest == "" || d.at.Before(at) {
				oldest, at = k, d.at
			}
		}
		delete(q.pending, oldest)
	}
	q.pending[key] = deferredExpansion{rec: rec, lib: lib, container: container, at: time.Now()}
}

// deferExpansion waits for a real job transition. One waiter drains the
// plugin's queued containers in order and parks them again if capacity fills.
func (c *KindCatalog) deferExpansion(key string, rec pluginitems.KindRecord, lib core.Library, container core.KindItem, retry <-chan struct{}) {
	q := &c.expansionQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	q.add(key, rec, lib, container)
	if q.blocked[rec.PluginID] != nil {
		return
	}
	if q.blocked == nil {
		q.blocked = make(map[string]<-chan struct{})
	}
	if c.background.Start(func(ctx context.Context) {
		select {
		case <-retry:
		case <-ctx.Done():
			return
		}
		q.mu.Lock()
		delete(q.blocked, rec.PluginID)
		batch := make([]deferredExpansion, 0)
		for key, expansion := range q.pending {
			if expansion.rec.PluginID == rec.PluginID {
				batch = append(batch, expansion)
				delete(q.pending, key)
			}
		}
		q.mu.Unlock()
		slices.SortStableFunc(batch, func(a, b deferredExpansion) int { return a.at.Compare(b.at) })
		for _, expansion := range batch {
			if ctx.Err() != nil {
				return
			}
			readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			c.expandContainer(readCtx, expansion.rec, expansion.lib, expansion.container, false)
			cancel()
		}
	}) {
		q.blocked[rec.PluginID] = retry
	}
}

// expandNamedContainer expands the one result container whose name is the
// query (an artist search) and adds its stored children to the results.
func (c *KindCatalog) expandNamedContainer(ctx context.Context, rec pluginitems.KindRecord, lib core.Library, query string, items []core.KindItem) ([]core.KindItem, core.RatingKey, map[core.RatingKey]bool) {
	if rec.Decl.Browse.Expand == nil {
		return items, 0, nil
	}
	want := searchName(query)
	if want == "" {
		return items, 0, nil
	}
	var hit *core.KindItem
	for i := range items {
		if rec.Decl.Browse.Expand.ExpandsLevel(items[i].Level) && searchName(items[i].Title) == want {
			hit = &items[i]
			break
		}
	}
	if hit == nil {
		return items, 0, nil
	}
	named := *hit
	if !core.IsShortSearch(query) && !core.SearchLocalOnly(ctx) {
		// Search can schedule an artist's discography, while opening the
		// artist explicitly may still wait for its first page.
		c.expandContainer(ctx, rec, lib, named, !core.LocalResponse(ctx))
	}
	page, err := c.items.Children(ctx, named.Ref, "", 200)
	if err != nil || len(page.Items) == 0 {
		return items, 0, nil
	}
	discography := make(map[core.RatingKey]bool, len(page.Items))
	seen := make(map[core.RatingKey]bool, len(items)+len(page.Items))
	for _, it := range items {
		seen[it.Key] = true
	}
	for _, it := range page.Items {
		if it.Key == 0 {
			continue
		}
		discography[it.Key] = true
		if !seen[it.Key] {
			seen[it.Key] = true
			items = append(items, it)
		}
	}
	return items, named.Key, discography
}

// searchName folds a name for "is this exactly what was searched": case,
// punctuation, spacing and a leading "the" do not matter.
func searchName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '&':
			b.WriteString("and")
		}
	}
	out := b.String()
	return strings.TrimPrefix(out, "the")
}
