package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/localmedia"
)

// A better file added for a film already watched is the one its page names and
// Play opens, and the other way round when it is removed again.
func TestPageNamesTheBetterLocalFileAsPlayOpensIt(t *testing.T) {
	const web, remux = "Test Movie (2000) WEBDL-720p.mkv", "Test Movie (2000) Bluray-1080p REMUX.mkv"
	for _, p := range []core.Protocol{"jellyfin", "emby", "silo", "vela", "plex"} {
		t.Run(string(p), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			f := &fallbackPage{t: t, dir: t.TempDir(), p: p,
				media: &pageMedia{operabilityMedia: &operabilityMedia{tmdb: 1, relID: "A", body: make([]byte, 8<<20)}}}
			var root int64
			f.a, f.v, f.c = openPageApp(t, f.dir, f.media, p)
			t.Cleanup(func() { f.a.Close() })
			svc := f.a.localMediaService()
			lib, err := f.a.libraries.CreateLocalFolders(ctx, "Films", core.Presentations{})
			if err != nil {
				t.Fatal(err)
			}
			created, err := svc.CreateRoot(ctx, lib.ID, dir)
			if err != nil {
				t.Fatal(err)
			}
			root = created.ID
			change := func(name string, op localmedia.Op) {
				t.Helper()
				path := filepath.Join(dir, name)
				if op == localmedia.OpMissing {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, append([]byte(name), bytes.Repeat([]byte("x"), 8<<20)...), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := svc.ApplyChanges(ctx, root, []localmedia.Change{{Op: op, Entry: localmedia.Entry{
					RelPath: name, Size: int64(len(name) + 8<<20), ModTime: time.Unix(1700000000, 0), Kind: localmedia.KindVideo}}}); err != nil {
					t.Fatal(err)
				}
				if op == localmedia.OpMissing {
					return
				}
				if err := svc.ApplyProposals(ctx, root, []localmedia.Proposal{{RelPath: name, Kind: "movie",
					Candidates: []localmedia.Candidate{{TMDB: 999, Title: "Test Movie", Year: 2000, Kind: "movie", Score: 1}},
					Confidence: 1, Source: "parse+search"}}); err != nil {
					t.Fatal(err)
				}
			}
			agree := func(when, want, mark string) {
				t.Helper()
				var label string
				for range 8 {
					label, _, _ = f.c.labelAndTracks(p)
					time.Sleep(250 * time.Millisecond)
				}
				ps := f.play("", when)
				t.Logf("%s: page{%s}; Play opened %s", when, label, ps.Resolution.Release.Name)
				if !strings.Contains(ps.Resolution.Release.Name, want) {
					t.Errorf("%s: Play opened %s", when, ps.Resolution.Release.Name)
				}
				if !strings.Contains(label, mark) {
					t.Errorf("%s: the page does not name %s: %s", when, mark, label)
				}
				f.watched(ps)
			}
			change(web, localmedia.OpAdded)
			agree("first", "720p", "720")
			change(remux, localmedia.OpAdded)
			agree("added", "REMUX", "1080")
			change(remux, localmedia.OpMissing)
			agree("removed", "720p", "720")
		})
	}
}
