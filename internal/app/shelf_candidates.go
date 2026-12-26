package app

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
)

const (
	// shelfCandidatesFresh is how long read shelves serve the next request.
	// Home itself is refreshed at the same pace.
	shelfCandidatesFresh = time.Minute
	shelfCandidatesLimit = 256
	shelfCandidatesRead  = 30 * time.Second
)

// shelfCandidates shares a plugin library's shelves between the requests of
// one viewer. An app opens Home with a request per row, and each of them asks
// for the shelves of every plugin library.
type shelfCandidates struct {
	mu      sync.Mutex
	entries map[string]shelfCandidatesEntry
	flight  singleflight.Group
	now     func() time.Time
}

type shelfCandidatesEntry struct {
	stamp string
	at    time.Time
	rows  []core.HomeRow
}

// rows returns the shelves kept under key while stamp is unchanged, and reads
// them once otherwise, however many requests are waiting. A failed read is
// not kept.
func (c *shelfCandidates) rows(ctx context.Context, key, stamp string, read func(context.Context) ([]core.HomeRow, error)) []core.HomeRow {
	if rows, ok := c.stored(key, stamp); ok {
		return rows
	}
	// The read outlives a caller that leaves: the others still need it.
	result := c.flight.DoChan(key+"\x00"+stamp, func() (any, error) {
		if rows, ok := c.stored(key, stamp); ok {
			return rows, nil
		}
		readCtx, cancel := context.WithTimeout(frontend.DetachQueryStats(context.WithoutCancel(ctx)), shelfCandidatesRead)
		defer cancel()
		rows, err := read(readCtx)
		if err != nil {
			return nil, err
		}
		c.store(key, stamp, rows)
		return rows, nil
	})
	select {
	case <-ctx.Done():
		return nil
	case r := <-result:
		rows, _ := r.Val.([]core.HomeRow)
		return cloneShelfCandidates(rows)
	}
}

func (c *shelfCandidates) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *shelfCandidates) stored(key, stamp string) ([]core.HomeRow, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || e.stamp != stamp || c.clock().Sub(e.at) >= shelfCandidatesFresh {
		return nil, false
	}
	return cloneShelfCandidates(e.rows), true
}

func (c *shelfCandidates) store(key, stamp string, rows []core.HomeRow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.entries == nil {
		c.entries = map[string]shelfCandidatesEntry{}
	}
	if len(c.entries) >= shelfCandidatesLimit {
		for k, e := range c.entries {
			if now.Sub(e.at) >= shelfCandidatesFresh {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= shelfCandidatesLimit {
			clear(c.entries)
		}
	}
	c.entries[key] = shelfCandidatesEntry{stamp: stamp, at: now, rows: rows}
}

// Callers arrange and filter the rows, so each gets its own lists.
func cloneShelfCandidates(rows []core.HomeRow) []core.HomeRow {
	out := slices.Clone(rows)
	for i := range out {
		out[i].Items = slices.Clone(out[i].Items)
		out[i].Hub.Items = slices.Clone(out[i].Hub.Items)
	}
	return out
}

var errNoShelfStamp = errors.New("the viewer's revision is not available")

// shelfCandidatesStamp changes when something decides anew what the viewer
// may see: their history, hidden titles, choices, rules and libraries.
func (a *App) shelfCandidatesStamp(ctx context.Context, svc *surfaceExperience, v *core.User) (string, error) {
	rev, ok, err := svc.HomeRevision(ctx, v)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errNoShelfStamp
	}
	parts := []string{rev.Listing, strconv.FormatInt(rev.Policy, 10), strconv.FormatUint(a.libraries.Generation(), 10), v.MaxContentRating, strings.Join(v.AudioLanguages, ","), strings.Join(v.SubtitleLanguages, ",")}
	if v.IsOwner {
		parts = append(parts, "owner")
	}
	for _, id := range v.AllowedLibraries {
		parts = append(parts, strconv.FormatInt(int64(id), 10))
	}
	return strings.Join(parts, "|"), nil
}
