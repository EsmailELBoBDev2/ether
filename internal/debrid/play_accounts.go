package debrid

import (
	"context"
	"iter"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type playAccount struct {
	entry     *entry
	torrentID string
	marked    bool
	skipReadd bool
}

// Interactive acquisition can use an in-memory holding account or a cache
// hint immediately. The provider still reconciles its own account when needed
// before adding. A cold inventory on a different account cannot delay that
// first attempt. After it fails, retain the cross-account holding lookup
// before trying additional accounts.
func (s *Service) playAccountOrder(ctx context.Context, entries []*entry, rel core.Release, wait *time.Duration) iter.Seq[playAccount] {
	return func(yield func(playAccount) bool) {
		started := time.Now()
		var first *entry
		var firstID string
		var ordered []*entry
		var held map[*entry]string
		var marked map[*entry]bool
		if len(entries) > 1 && rel.InfoHash != "" && core.ExplicitPlay(ctx) && !lowPriority(ctx) && !core.IsReleaseHealthCheck(ctx) {
			held = make(map[*entry]string)
			for _, e := range entries {
				if e.blocked(s.now()) != nil {
					continue
				}
				switch p := e.p.(type) {
				case knownTorrentFinder:
					held[e] = p.findKnown(rel.InfoHash)
				case *realDebrid:
					held[e], _ = p.list.known(p.opts.Now(), rel.InfoHash)
				}
				if held[e] == "" {
					delete(held, e)
				}
			}
			ordered, marked = s.orderMarkedAccounts(ctx, entries, rel, held)
			first = ordered[0]
			firstID = held[first]
			*wait += time.Since(started)
			if !yield(playAccount{entry: first, torrentID: firstID, marked: marked[first], skipReadd: len(held) > 1}) || ctx.Err() != nil {
				return
			}
			started = time.Now()
		}
		ordered, held, marked = s.markedFirst(ctx, entries, rel)
		*wait += time.Since(started)
		for _, e := range ordered {
			id := held[e]
			if e == first && (id == "" || id == firstID) {
				continue
			}
			if canCheckAccount(ctx, e, held) && !yield(playAccount{entry: e, torrentID: id, marked: marked[e], skipReadd: len(held) > 1}) {
				return
			}
		}
	}
}
