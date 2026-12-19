package stats

import (
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
)

// Source kinds History shows beside a recorded title.
const (
	sourceKindUsenet  = "usenet"
	sourceKindTorrent = "torrent"
)

// playSourceKind reports whether the release a play opened came from Usenet
// or a torrent. A debrid service can serve either, so this follows the
// release, not the service named in origin. Local files, add-on HTTP links
// and live TV report no kind.
func playSourceKind(p *core.PlaySession) string {
	if p == nil || p.Resolution == nil {
		return ""
	}
	r := p.Resolution.Release
	switch {
	case r.Protocol == core.ProtocolTorrent || r.TorrentInfoHash() != "":
		return sourceKindTorrent
	case r.DeliveryOrigin() == "Usenet" || strings.HasPrefix(r.GUID, "nzb:"):
		return sourceKindUsenet
	}
	return ""
}
