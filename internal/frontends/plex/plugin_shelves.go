package plex

import (
	"context"
	"fmt"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/frontend/kit/reqmemo"
)

const pluginShelfReadTimeout = 12 * time.Second

// Share only source rows. Each response still applies its own page size,
// visibility and metadata rendering.
func (s *Server) readPluginShelfRows(ctx context.Context, pr *Request, sec Section, reader frontend.PluginLibraryRowsReader) ([]frontend.Row, error) {
	dev := plexDevice(pr)
	scope, _, ok := s.shelfScope(ctx, pr)
	if !ok {
		return reader.PluginLibraryRows(ctx, pr.User, dev, sec.IDString(), "")
	}
	rev, _, err := s.homeRevision(ctx, pr.User)
	if err != nil {
		return nil, err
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
		return rows, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case got := <-result:
		if got.Err != nil {
			return nil, got.Err
		}
		return got.Val.([]frontend.Row), ctx.Err()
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
