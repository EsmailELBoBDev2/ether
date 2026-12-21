package stats

import "github.com/braedonsaunders/ether/internal/core"

// playSourceKind reports whether the release a play opened came from Usenet
// or a torrent. A debrid service can serve either, so this follows the
// release, not the service named in origin. Local files, add-on HTTP links
// and live TV report no kind.
func playSourceKind(p *core.PlaySession) string {
	if p == nil || p.LiveChannel != nil {
		return ""
	}
	if p.Resolution != nil {
		return p.Resolution.Release.PlaybackSourceKind()
	}
	// Playback events and cluster snapshots carry display fields only.
	if p.PlaybackSource != nil {
		switch p.PlaybackSource.SourceKind {
		case core.PlaybackSourceUsenet, core.PlaybackSourceTorrent:
			return p.PlaybackSource.SourceKind
		}
	}
	return ""
}
