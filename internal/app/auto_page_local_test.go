package app

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
)

// localPage is a fallbackPage whose film also has files in a library of its own.
type localPage struct {
	*fallbackPage
	files string
	root  int64
}

func newLocalPage(t *testing.T, p core.Protocol, online int64) *localPage {
	t.Helper()
	f := &localPage{fallbackPage: &fallbackPage{t: t, dir: t.TempDir(), p: p,
		media: &pageMedia{operabilityMedia: &operabilityMedia{tmdb: online, relID: "A", body: make([]byte, 8<<20)}}}, files: t.TempDir()}
	f.a, f.v, f.c = openPageApp(t, f.dir, f.media, p)
	t.Cleanup(func() { f.a.Close() })
	if p == "plex" {
		f.c.headers["X-Plex-Client-Profile-Extra"] = "add-direct-play-profile(type=videoProfile&container=mkv,mp4&videoCodec=h264,hevc&audioCodec=aac)+add-limitation(scope=videoCodec&scopeName=h264&type=upperBound&name=video.height&value=2160)"
	}
	// The limits for copies on the net do not shut out a file the owner has.
	if err := f.a.cfg.Update(func(c *config.Config) error {
		for i := range c.Quality.Profiles {
			c.Quality.Profiles[i].MinSizeMBPerMin = 1
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lib, err := f.a.libraries.CreateLocalFolders(t.Context(), "Films", core.Presentations{})
	if err != nil {
		t.Fatal(err)
	}
	created, err := f.a.localMediaService().CreateRoot(t.Context(), lib.ID, f.files)
	if err != nil {
		t.Fatal(err)
	}
	f.root = created.ID
	return f
}

func (f *localPage) change(name string, op localmedia.Op) {
	f.t.Helper()
	if err := f.a.localMediaService().ApplyChanges(f.t.Context(), f.root, []localmedia.Change{{Op: op, Entry: localmedia.Entry{
		RelPath: name, Size: int64(len(name) + 8<<20), ModTime: time.Unix(1700000000, 0), Kind: localmedia.KindVideo}}}); err != nil {
		f.t.Fatal(err)
	}
}

// add puts the file into the library, matched and measured.
func (f *localPage) add(name string) {
	f.t.Helper()
	ctx, svc := f.t.Context(), f.a.localMediaService()
	if err := os.WriteFile(filepath.Join(f.files, name), append([]byte(name), bytes.Repeat([]byte("x"), 8<<20)...), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.change(name, localmedia.OpAdded)
	if err := svc.ApplyProposals(ctx, f.root, []localmedia.Proposal{{RelPath: name, Kind: "movie",
		Candidates: []localmedia.Candidate{{TMDB: 999, Title: "Test Movie", Year: 2000, Kind: "movie", Score: 1}},
		Confidence: 1, Source: "parse+search"}}); err != nil {
		f.t.Fatal(err)
	}
	var id int64
	if err := f.a.db.QueryRowContext(ctx, "SELECT id FROM local_files WHERE relpath=?", name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	raw, err := localmedia.NewProbe(measured(name)).Marshal()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := svc.SetProbe(ctx, id, raw); err != nil {
		f.t.Fatal(err)
	}
}

func (f *localPage) remove(name string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.files, name)); err != nil {
		f.t.Fatal(err)
	}
	f.change(name, localmedia.OpMissing)
}

// A better file added for a film already watched is the one its page names and
// Play opens, and the other way round when it is removed again. An open page
// compares the copy played last with the others, and an earlier pick by hand is
// stored: neither may bring back the name of the smaller file.
func TestPageNamesTheBetterLocalFileAsPlayOpensIt(t *testing.T) {
	const small, big = "Test Movie (2000) Bluray-1080p REMUX.mp4", "Test Movie (2000) Bluray-2160p REMUX.mp4"
	for _, p := range []core.Protocol{"jellyfin", "emby", "silo", "vela", "plex"} {
		t.Run(string(p), func(t *testing.T) {
			f := newLocalPage(t, p, 999)
			var last *core.PlaySession
			agree := func(when, want string, marks ...string) {
				t.Helper()
				var label string
				for range 4 {
					label, _, _ = f.c.labelAndTracks(p)
					if last != nil {
						f.a.playback.WeighPlayed(f.v, last.Client, pageFilm.Key, core.PlayedPage{})
					}
					time.Sleep(400 * time.Millisecond)
				}
				last = f.play("", when)
				if last.Resolution.Release.Name != want {
					t.Errorf("%s: Play opened %s", when, last.Resolution.Release.Name)
				}
				if !slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(label, m) }) {
					t.Errorf("%s: Play opens %s, the page names %s", when, want, label)
				}
				f.watched(last)
				f.c.labelAndTracks(p) // the page is open when the files change
			}
			f.add(small)
			agree("first", small, "1080")
			title, err := f.a.catalog.Get(t.Context(), pageFilm.Key)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.a.resolver.RecordViewerChoice(t.Context(), f.v.ID, title, last.Resolution.Release.ID, last.Resolution.Release, nil); err != nil {
				t.Fatal(err)
			}
			f.add(big)
			agree("added", big, "=4K", "=4k", "=2160", "· 4K")
			f.remove(big)
			agree("removed", small, "1080")
			if err := os.WriteFile(filepath.Join(f.files, big), append([]byte(big), bytes.Repeat([]byte("x"), 8<<20)...), 0o644); err != nil {
				t.Fatal(err)
			}
			f.change(big, localmedia.OpAdded)
			agree("back", big, "=4K", "=4k", "=2160", "· 4K")
		})
	}
}

// measured is what a probe of the file with this name finds.
func measured(name string) core.MediaInfo {
	w, h := 1920, 1080
	if strings.Contains(name, "2160p") {
		w, h = 3840, 2160
	}
	return core.MediaInfo{Container: "mp4", Duration: 90 * time.Minute, Size: int64(len(name) + 8<<20), BitrateKbps: 4000,
		Streams: []core.StreamInfo{
			{Index: 0, Type: "video", Codec: "h264", Width: w, Height: h, Default: true},
			{Index: 1, Type: "audio", Codec: "aac", Channels: 2, Default: true, Language: "eng"},
		}}
}
