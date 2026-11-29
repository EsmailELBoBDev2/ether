package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

const (
	pluginShelfReadTimeout           = 12 * time.Second
	pluginShelfFallbackAfter         = 3 * time.Second
	pluginShelfLastGoodTTL           = time.Minute
	pluginShelfLastGoodMaxEntries    = 16
	pluginShelfLastGoodMaxEntryBytes = 512 << 10
)

type pluginShelfSnapshot struct {
	rows    []frontend.Row
	expires time.Time
}

type pluginShelfSnapshots struct {
	mu      sync.Mutex
	entries map[string]pluginShelfSnapshot
}

func (c *pluginShelfSnapshots) store(key string, snapshot pluginShelfSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]pluginShelfSnapshot)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= pluginShelfLastGoodMaxEntries {
		var oldest string
		for k, entry := range c.entries {
			if oldest == "" || entry.expires.Before(c.entries[oldest].expires) {
				oldest = k
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = snapshot
}

// Share only source rows. Each response still applies its own page size,
// visibility and metadata rendering.
func (s *Server) readPluginShelfRows(ctx context.Context, pr *Request, sec Section, reader frontend.PluginLibraryRowsReader, candidates []string) ([]frontend.Row, bool, error) {
	dev := plexDevice(pr)
	scope, _, ok := s.shelfScope(ctx, pr)
	if !ok {
		rows, err := reader.PluginLibraryRows(ctx, pr.User, dev, sec.IDString(), "")
		return rows, false, err
	}
	rev, known, err := s.homeRevision(ctx, pr.User)
	if err != nil {
		return nil, false, err
	}
	hard, soft := s.homeStamps(pr, rev)
	key := fmt.Sprintf("%s/%d/%q/%q/%d/%q", scope, sec.ID, dev.ID, hard.authorization, hard.kindSync, soft)
	result := s.pluginShelfReads.DoChan(key, func() (any, error) {
		// A disconnected client can stop waiting while other callers still
		// need the read. Use independent request memoization for the worker.
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), pluginShelfReadTimeout)
		defer cancel()
		if s.ctx != nil {
			stop := context.AfterFunc(s.ctx, cancel)
			defer stop()
		}
		work = reqmemo.With(frontend.WithFreshRequestMemo(work))
		rows, err := reader.PluginLibraryRows(s.exp().NoProviderWait(work), pr.User, dev, sec.IDString(), "")
		if err == nil {
			err = work.Err()
		}
		if err == nil && known {
			// Keep only item shelves, without layout or duplicate entries.
			var retained []frontend.Row
			for _, row := range rows {
				if items := pluginShelfTitles(row); len(items) > 0 {
					retained = append(retained, frontend.Row{ID: row.ID, Title: row.Title, Items: items})
				}
			}
			payload, marshalErr := json.Marshal(retained)
			if marshalErr != nil || len(payload) > pluginShelfLastGoodMaxEntryBytes {
				retained = nil // a successful read supersedes any previous value
			}
			s.pluginShelfLastGood.store(key, pluginShelfSnapshot{rows: retained, expires: s.now().Add(pluginShelfLastGoodTTL)})
		}
		return rows, err
	})
	var snapshot pluginShelfSnapshot
	var fallback <-chan time.Time
	if known && len(candidates) > 0 {
		s.pluginShelfLastGood.mu.Lock()
		snapshot = s.pluginShelfLastGood.entries[key]
		s.pluginShelfLastGood.mu.Unlock()
	}
	if slices.ContainsFunc(snapshot.rows, func(row frontend.Row) bool { return matchHubID(row.ID, candidates) }) && s.now().Before(snapshot.expires) {
		timer := time.NewTimer(pluginShelfFallbackAfter)
		defer timer.Stop()
		fallback = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-fallback:
			fallback = nil
			if ctx.Err() == nil && s.now().Before(snapshot.expires) {
				return snapshot.rows, true, nil
			}
		case got := <-result:
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if got.Err == nil {
				return got.Val.([]frontend.Row), false, nil
			}
			if fallback != nil && s.now().Before(snapshot.expires) &&
				!errors.Is(got.Err, frontend.ErrNotFound) && !errors.Is(got.Err, frontend.ErrUnauthorized) && !errors.Is(got.Err, frontend.ErrForbidden) {
				s.log.Warn("using last plugin shelf rows", "section", sec.ID, "err", got.Err)
				return snapshot.rows, true, nil
			}
			return nil, false, got.Err
		}
	}
}

// Surface rows have a dedicated renderer and never become shelf item hubs.
func pluginShelfTitles(row frontend.Row) []frontend.Title {
	if row.Layout.Present.Surface != nil {
		return nil
	}
	if len(row.Items) > 0 {
		return row.Items
	}
	var items []frontend.Title
	for _, entry := range row.Entries {
		if entry.Title != nil {
			items = append(items, *entry.Title)
		}
	}
	return items
}
