package debrid

import (
	"context"
	"iter"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
)

type moreHeldAccountsKey struct{}

func hasOtherHoldingAccount(ctx context.Context) bool {
	moreHeld, _ := ctx.Value(moreHeldAccountsKey{}).(func() bool)
	return moreHeld != nil && moreHeld()
}

type playAccount struct {
	entry     *entry
	torrentID string
	marked    bool
	skipReadd bool
	moreHeld  func() bool
}

// playAccountOrder starts acquisition as soon as the highest-priority holding
// account is known. Later account reads cannot change that choice. If its item
// is gone, re-add still waits for the same complete holding-account decision.
func (s *Service) playAccountOrder(ctx context.Context, entries []*entry, rel core.Release, wait *time.Duration) iter.Seq[playAccount] {
	return func(yield func(playAccount) bool) {
		var first *entry
		var held map[*entry]string
		var ordered []*entry
		var marked map[*entry]bool
		started := time.Now()
		if len(entries) > 1 && rel.InfoHash != "" && core.ExplicitPlay(ctx) && !lowPriority(ctx) && !core.IsReleaseHealthCheck(ctx) {
			lookup, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			reports := make([]chan string, len(entries))
			for i := range reports {
				reports[i] = make(chan string, 1)
			}
			lookupStarted := started
			go func() {
				defer close(done)
				held = s.lookupAccountTorrents(lookup, entries, rel.InfoHash, func(i int, id string) {
					reports[i] <- id
				})
				s.log.DebugContext(lookup, "debrid play account lookup", "release", rel.ID,
					"accounts", len(entries), "holding", len(held), "lookup_ms", time.Since(lookupStarted).Milliseconds())
			}()
			defer func() {
				cancel()
				<-done
			}()
			for i, report := range reports {
				select {
				case id := <-report:
					if id == "" {
						continue
					}
					first = entries[i]
					*wait += time.Since(started)
					if !yield(playAccount{entry: first, torrentID: id, moreHeld: func() bool {
						select {
						case <-done:
							return len(held) > 1
						case <-ctx.Done():
							return true
						}
					}}) {
						return
					}
					started = time.Now()
				case <-ctx.Done():
					return
				}
				break
			}
			<-done
			ordered, marked = s.orderMarkedAccounts(ctx, entries, rel, held)
		} else {
			ordered, held, marked = s.markedFirst(ctx, entries, rel)
		}
		*wait += time.Since(started)
		for _, e := range ordered {
			if e != first && canCheckAccount(ctx, e, held) {
				if !yield(playAccount{entry: e, torrentID: held[e], marked: marked[e], skipReadd: len(held) > 1}) {
					return
				}
			}
		}
	}
}
