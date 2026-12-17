package stats

import "github.com/braedonsaunders/ether/internal/core"

func playbackPositionMS(p *core.PlaySession) int64 {
	if p.ViewOffset == nil {
		return -1
	}
	return *p.ViewOffset
}
