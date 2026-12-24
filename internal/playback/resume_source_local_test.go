package playback

import (
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

// A half watched local file goes on from that file, whichever source the owner
// prefers for everything else.
func TestLocalFileResumesUnderEverySourceSetting(t *testing.T) {
	h := newHarness(t, nil, nil)
	file := core.Release{ID: "local:42", GUID: "local-file:42", Protocol: "direct", Size: 1 << 30}
	plugin := core.Release{ID: "plugin", GUID: "plugin:x:file:1", Protocol: "direct", Size: 1 << 30}
	torrent := core.Release{ID: "torrent", Protocol: core.ProtocolTorrent}
	for _, source := range []string{"", "usenet", "debrid", "iptv"} {
		for _, always := range []bool{false, true} {
			cfg := h.m.config()
			cfg.Resolver.SourcePreference, cfg.Resolver.SourceAlwaysFirst = source, always
			h.m.SetConfig(cfg)
			if !h.m.resumeSourceAllowed(file) {
				t.Errorf("%q, always %v: refuses the local file", source, always)
			}
			if source == "usenet" && always && h.m.resumeSourceAllowed(plugin) {
				t.Errorf("always %s: takes a plugin's file for the owner's", source)
			}
			if source == "usenet" && h.m.resumeSourceAllowed(torrent) {
				t.Errorf("%q, always %v: takes a torrent", source, always)
			}
		}
	}
}
