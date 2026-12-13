// Package liveguide provides shared guide window collection for IPTV frontends.
package liveguide

import (
	"context"
	"errors"
	"time"

	"github.com/braedonsaunders/ether/internal/frontend"
)

// AiringKey identifies a programme across overlapping reads.
type AiringKey struct {
	channel, id, title string
	start, end         int64
}

// Key returns the identity of a guide airing.
func Key(p frontend.LiveProgramme) AiringKey {
	return AiringKey{p.ChannelID, p.ID, p.Title, p.Start.UnixNano(), p.End.UnixNano()}
}

// Collect divides capped responses until each subquery is complete. A
// programme crossing a time split is returned only once.
func Collect(ctx context.Context, viewer *frontend.Viewer, query frontend.LiveGuideQuery, read func(context.Context, *frontend.Viewer, frontend.LiveGuideQuery) ([]frontend.LiveProgramme, error)) ([]frontend.LiveProgramme, error) {
	if len(query.Channels) == 0 {
		return nil, nil
	}
	seen := make(map[AiringKey]bool)
	var result []frontend.LiveProgramme
	var collect func(frontend.LiveGuideQuery) error
	collect = func(q frontend.LiveGuideQuery) error {
		page, err := read(ctx, viewer, q)
		if err != nil {
			return err
		}
		if len(page) >= q.Limit {
			left, right := q, q
			if len(q.Channels) > 1 {
				middle := len(q.Channels) / 2
				left.Channels, right.Channels = q.Channels[:middle], q.Channels[middle:]
			} else {
				if q.Until.Sub(q.From) <= time.Second {
					return errors.New("guide result exceeds capacity")
				}
				middle := q.From.Add(q.Until.Sub(q.From) / 2)
				left.Until, right.From = middle, middle
			}
			if err := collect(left); err != nil {
				return err
			}
			return collect(right)
		}
		for _, p := range page {
			key := Key(p)
			if !seen[key] {
				seen[key] = true
				result = append(result, p)
			}
		}
		return nil
	}
	if err := collect(query); err != nil {
		return nil, err
	}
	return result, nil
}
