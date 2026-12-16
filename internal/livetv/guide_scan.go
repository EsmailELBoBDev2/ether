package livetv

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/store"
)

func init() {
	// The maximum duration lets the start-time index seek directly to the
	// earliest possible overlap, including long airings crossing the window.
	store.Register("livetv", 41, `CREATE INDEX livetv_programmes_duration
		ON livetv_programmes(source_id, channel_id, (end_ms - start_ms) DESC);`)
}

const (
	guideScanFirstPage    = 16
	guideScanNextPage     = 128
	guideScanChannelBatch = 32
)

type guideScanRow struct {
	Programme
	order   int
	startMS int64
}

// ScanGuide visits authorized programmes in start-time and lineup order.
// The caller supplies the viewer's permitted lineup. The scan retains a
// bounded provider batch and one head per virtual schedule.
func (s *Service) ScanGuide(ctx context.Context, u *core.User, channels []Channel, from, until, minStart time.Time, partialVirtual bool, visit func(Programme) error) error {
	if len(channels) == 0 {
		return nil
	}
	ctx, _, err := s.withPolicy(ctx, u)
	if err != nil {
		return err
	}
	var ready map[string]bool
	if partialVirtual {
		ctx, ready, err = s.withOnNowVirtual(ctx, channels)
	} else {
		ctx, err = s.withVirtualGuide(ctx, channels)
	}
	if err != nil {
		return err
	}
	virtual := &virtualGuideHeads{}
	keys := make([][2]string, len(channels))
	hasProvider := false
	for n, c := range channels {
		if !s.audienceAllowed(ctx, u, c) {
			continue
		}
		if c.Kind == "virtual" {
			if partialVirtual && !ready[c.ID] {
				continue
			}
			next, err := s.virtualGuideScan(ctx, c, u, from, until, partialVirtual)
			if err != nil {
				return err
			}
			if p, ok := next(); ok {
				heap.Push(virtual, virtualGuideHead{guideScanRow{Programme: p, order: n}, next})
			}
		} else if c.GuideID != "" {
			keys[n] = [2]string{guideSource(c), c.GuideID}
			hasProvider = true
		}
	}
	emit := func(row guideScanRow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.allowedProgramme(ctx, u, channels[row.order], &row.Programme) {
			return visit(row.Programme)
		}
		return nil
	}
	emitVirtual := func() error {
		head := (*virtual)[0]
		if err := emit(head.guideScanRow); err != nil {
			return err
		}
		if p, ok := head.next(); ok {
			(*virtual)[0].Programme = p
			heap.Fix(virtual, 0)
		} else {
			heap.Pop(virtual)
		}
		return nil
	}
	if hasProvider {
		err := s.scanProviderGuide(ctx, channels, keys, from, until, minStart, func(row guideScanRow) error {
			for virtual.Len() > 0 && guideScanLess((*virtual)[0].guideScanRow, row) {
				if err := emitVirtual(); err != nil {
					return err
				}
			}
			return emit(row)
		})
		if err != nil {
			return err
		}
	}
	for virtual.Len() > 0 {
		if err := emitVirtual(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) scanProviderGuide(ctx context.Context, channels []Channel, keys [][2]string, from, until, minStart time.Time, emit func(guideScanRow) error) error {
	heads := &virtualGuideHeads{}
	pages := make([][]guideScanRow, len(keys))
	full := make([]bool, len(keys))
	startCeiling := ceilMillis(until)
	startFloor := int64(-1 << 63)
	if !minStart.IsZero() {
		startFloor = minStart.UnixMilli()
	}
	load := func(positions []int, after *int64) error {
		limit := guideScanFirstPage
		if after != nil {
			limit = guideScanNextPage
		}
		queries := make([]string, 0, len(positions))
		var args []any
		for _, pos := range positions {
			source, guide := keys[pos][0], keys[pos][1]
			query := `SELECT * FROM (
				SELECT CAST(? AS INTEGER), start_ms, data
				FROM livetv_programmes WHERE source_id=? AND channel_id=?
				AND start_ms>=? AND start_ms<? AND end_ms>?`
			args = append(args, pos, source, guide, startFloor, startCeiling, from.UnixMilli())
			if after == nil {
				query += ` AND start_ms > CAST(? AS BIGINT) - COALESCE((
					SELECT end_ms-start_ms FROM livetv_programmes
					WHERE source_id=? AND channel_id=?
					ORDER BY end_ms-start_ms DESC LIMIT 1),0)`
				args = append(args, from.UnixMilli(), source, guide)
			} else {
				query += ` AND start_ms>?`
				args = append(args, *after)
			}
			queries = append(queries, query+` ORDER BY start_ms LIMIT ?) AS channel_page`)
			args = append(args, limit)
		}
		rows, err := s.o.DB.QueryContext(ctx, strings.Join(queries, " UNION ALL "), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			var row guideScanRow
			if err = rows.Scan(&row.order, &row.startMS, &raw); err == nil {
				err = json.Unmarshal(raw, &row.Programme)
			}
			if err != nil {
				return err
			}
			row.ChannelID = channels[row.order].ID
			row.guideArtworkSource = keys[row.order][0]
			row.ID = fmt.Sprintf("%s-%d", row.ChannelID, row.Start.UnixMilli())
			pages[row.order] = append(pages[row.order], row)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, pos := range positions {
			page := pages[pos]
			full[pos] = len(page) == limit
			if len(page) != 0 {
				// UNION ALL does not promise an order for the compound result.
				slices.SortFunc(page, func(a, b guideScanRow) int { return cmp.Compare(a.startMS, b.startMS) })
				heap.Push(heads, virtualGuideHead{guideScanRow: page[0]})
			}
		}
		return nil
	}
	positions := make([]int, 0, guideScanChannelBatch)
	for pos, key := range keys {
		if key[1] == "" {
			continue
		}
		positions = append(positions, pos)
		if len(positions) == guideScanChannelBatch {
			if err := load(positions, nil); err != nil {
				return err
			}
			positions = positions[:0]
		}
	}
	if len(positions) != 0 {
		if err := load(positions, nil); err != nil {
			return err
		}
	}
	for heads.Len() > 0 {
		head := heap.Pop(heads).(virtualGuideHead).guideScanRow
		if err := emit(head); err != nil {
			return err
		}
		page := pages[head.order]
		if len(page) > 1 {
			pages[head.order] = page[1:]
			heap.Push(heads, virtualGuideHead{guideScanRow: page[1]})
		} else {
			pages[head.order] = nil
			if full[head.order] {
				if err := load([]int{head.order}, &head.startMS); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) virtualGuideScan(ctx context.Context, c Channel, u *core.User, from, until time.Time, partial bool) (func() (Programme, bool), error) {
	if c.Personal != nil {
		s.demandPersonalReadiness(c, u)
		var batch []Programme
		return func() (Programme, bool) {
			if len(batch) == 0 && from.Before(until) {
				batch, _ = s.personalProgrammesLimit(ctx, c, u, from, until, 32)
				batch = s.readyProgrammes(c, batch)
				if len(batch) < 32 {
					from = until
				} else {
					from = batch[len(batch)-1].End
				}
			}
			if len(batch) == 0 {
				return Programme{}, false
			}
			p := batch[0]
			batch = batch[1:]
			return p, true
		}, nil
	}
	if !partial {
		if err := s.checkVirtualWindow(c, from, until); err != nil {
			return nil, err
		}
	}
	s.virtualGuide.mu.RLock()
	entry := s.virtualGuide.entries[c.ID]
	s.virtualGuide.mu.RUnlock()
	var schedule *compactProgrammes
	if entry != nil {
		if from.Before(entry.from) {
			from = entry.from
		}
		if until.After(entry.until) {
			until = entry.until
		}
		if until.After(from) {
			schedule = entry.guide
		}
	}
	first, end := schedule.bounds(from, until)
	s.mu.Lock()
	s.demandReadinessLocked(c.ID, 24*time.Hour)
	s.mu.Unlock()
	return func() (Programme, bool) {
		if first == end {
			return Programme{}, false
		}
		p := schedule.programme(c.ID, first)
		first++
		s.mu.Lock()
		sub, ok := s.programmeSubs[programmeReadinessKey(p)]
		s.mu.Unlock()
		if ok {
			sub.End = p.End
			p = sub
		}
		return p, true
	}, nil
}

type virtualGuideHead struct {
	guideScanRow
	next func() (Programme, bool)
}

type virtualGuideHeads []virtualGuideHead

func guideScanLess(a, b guideScanRow) bool {
	if !a.Start.Equal(b.Start) {
		return a.Start.Before(b.Start)
	}
	return a.order < b.order
}

func (h virtualGuideHeads) Len() int { return len(h) }
func (h virtualGuideHeads) Less(i, j int) bool {
	return guideScanLess(h[i].guideScanRow, h[j].guideScanRow)
}
func (h virtualGuideHeads) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *virtualGuideHeads) Push(x any)   { *h = append(*h, x.(virtualGuideHead)) }
func (h *virtualGuideHeads) Pop() any {
	last := len(*h) - 1
	head := (*h)[last]
	(*h)[last] = virtualGuideHead{}
	*h = (*h)[:last]
	return head
}
