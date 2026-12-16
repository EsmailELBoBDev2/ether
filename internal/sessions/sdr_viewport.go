package sessions

import "github.com/braedonsaunders/ether/internal/core"

func clearSDRViewport(opts *core.DecideOptions) {
	opts.SDRViewportMaxWidth = 0
	opts.SDRViewportMaxHeight = 0
}

func clearRememberedSDRViewport(opts *core.DecideOptions, res *core.Resolution) {
	if res != nil && res.Release.RememberedVersion {
		clearSDRViewport(opts)
	}
}

func (b *Broker) applyRememberedSDRViewport(opts *core.DecideOptions, ps *core.PlaySession, title *core.Title, userID int64, reused bool) {
	if opts.SDRViewportMaxWidth < 2 || opts.SDRViewportMaxHeight < 2 || ps.Resolution == nil || !ps.Resolution.Release.RememberedVersion {
		return
	}
	if reused {
		if choices, ok := b.deps.Playback.(interface {
			RememberedVersionMatches(int64, *core.Title, core.Release) bool
		}); ok && !choices.RememberedVersionMatches(userID, title, ps.Resolution.Release) {
			return
		}
	}
	clearSDRViewport(opts)
}
