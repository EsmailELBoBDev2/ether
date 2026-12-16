package sessions

import "github.com/braedonsaunders/ether/internal/core"

func clearSDRViewport(opts *core.DecideOptions) {
	opts.SDRViewportMaxWidth = 0
	opts.SDRViewportMaxHeight = 0
}
