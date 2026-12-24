package playback

import (
	"context"
	"testing"
	"time"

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

type ownFileResolver struct {
	*fakeResolver
	file *core.Resolution
}

func (r ownFileResolver) ResolveOwnFile(context.Context, core.ResolveRequest) *core.Resolution {
	return r.file
}

// Somebody has seen half of a film from the net, then the owner gets the file.
// The film goes on in the file, at the same place, unless that place is another
// scene there or the file cannot be opened.
func TestHalfWatchedFilmGoesOnInTheOwnFile(t *testing.T) {
	const length = 112 * time.Minute
	for name, tc := range map[string]struct {
		file    time.Duration // its length, 0 for unknown
		none    bool          // there is no own file
		broken  bool          // it cannot be opened
		started bool          // the film has a place to go on at
		want    string
	}{
		"the same film":          {file: length, started: true, want: "local:1"},
		"a few seconds longer":   {file: length + 20*time.Second, started: true, want: "local:1"},
		"shorter than the place": {file: 105 * time.Minute, started: true, want: "net"},
		"extended cut":           {file: length + 20*time.Minute, started: true, want: "net"},
		"length unknown":         {started: true, want: "net"},
		"it cannot be opened":    {file: length, started: true, broken: true, want: "net"},
		"no own file":            {none: true, started: true, want: "net"},
	} {
		t.Run(name, func(t *testing.T) {
			local := mkv("local:1", 4<<30, length)
			if tc.broken {
				local.OpenErr = core.ErrSourceUnavailable
			}
			h := newHarness(t, []*fakeRelease{mkv("net", 4<<30, length), local}, []string{"net"})
			res := ownFileResolver{fakeResolver: h.resolver}
			h.m.deps.Resolver = res
			caps := defaultCaps("tv")
			first, err := h.m.Prepare(t.Context(), owner, movieKey, caps)
			if err != nil {
				t.Fatal(err)
			}
			h.m.waitResumeSaves()
			h.m.Stop(first.ID)
			if tc.started {
				h.state.setStatus(owner.ID, core.WatchStatus{Key: movieKey, ViewOffset: 110 * time.Minute, Duration: length})
			}
			if !tc.none {
				res.file = &core.Resolution{Title: movieKey, NZB: []byte("nzb-local:1"), ResolvedAt: h.clock.Now(),
					Release: core.Release{ID: "local:1", Name: "local.mkv", GUID: "local-file:1", Protocol: "direct", Size: 4 << 30}}
				h.m.deps.Resolver = res
			}
			h.m.deps.ExternalMediaInfo = func(_ *core.Title, r core.Release, _ string) (core.MediaInfo, bool) {
				if !r.OwnLocalFile() || tc.file == 0 {
					return core.MediaInfo{}, false
				}
				info := first.Info
				info.Duration = tc.file
				return info, true
			}
			again, err := h.m.Prepare(t.Context(), owner, movieKey, caps)
			if err != nil {
				t.Fatal(err)
			}
			if got := again.Resolution.Release.ID; got != tc.want {
				t.Errorf("goes on from %s, want %s", got, tc.want)
			}
		})
	}
}
