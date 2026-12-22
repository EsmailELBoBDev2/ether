package subtitles

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/lifecycle"
	"github.com/braedonsaunders/ether/internal/store"
)

func TestPreparedSubtitleSearchDoesNotDownload(t *testing.T) {
	for _, quota := range []bool{false, true} {
		t.Run(map[bool]string{false: "working", true: "provider limit"}[quota], func(t *testing.T) {
			f := newOSFake(t)
			f.quota = quota
			s := newSvc(t, f, config.OpenSubtitles{}, t.TempDir())
			budget := NewAutomaticBudget(store.OpenTest(t))
			var work lifecycle.Group
			t.Cleanup(work.Close)
			p := automaticFixture()
			source := PreparedTrackSource{ReleaseID: "copy", Revision: "revision"}
			s.PrepareTracks(t.Context(), work.Start, budget, p, source, time.Time{})
			tracks := s.PrepareTracks(t.Context(), work.Start, budget, p, source, time.Now().Add(3*time.Second))
			if len(tracks) != 1 || !IsPreparedTrack(tracks[0].ExternalURL) || f.searches.Load() != 1 || f.downloads.Load() != 0 {
				t.Fatalf("tracks=%v searches=%d downloads=%d", tracks, f.searches.Load(), f.downloads.Load())
			}
			id := tracks[0].ExternalURL
			for _, forbidden := range []struct {
				viewer int64
				source PreparedTrackSource
			}{{p.Viewer + 1, source}, {p.Viewer, PreparedTrackSource{ReleaseID: "copy", Revision: "replaced"}}} {
				if _, _, err := s.OpenPreparedTrack(t.Context(), budget, forbidden.viewer, p.Title.Key, "play", forbidden.source, id, "vtt"); !errors.Is(err, core.ErrNotFound) {
					t.Fatalf("unbound track was served: %v", err)
				}
			}
			for range 2 {
				r, format, err := s.OpenPreparedTrack(t.Context(), budget, p.Viewer, p.Title.Key, "play", source, id, "vtt")
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(r)
				r.Close()
				if err != nil || format != "vtt" || !strings.HasPrefix(string(body), "WEBVTT") || strings.Contains(string(body), "Hallo") == quota {
					t.Fatalf("subtitle: format=%s body=%q err=%v", format, body, err)
				}
			}
			if f.downloads.Load() != 1 {
				t.Fatalf("downloads=%d, want one on the first authorized read", f.downloads.Load())
			}
		})
	}
}

func TestPreparedSubtitleCachesCopySpecificMiss(t *testing.T) {
	f := newOSFake(t)
	f.empty = true
	s := newSvc(t, f, config.OpenSubtitles{}, t.TempDir())
	var work lifecycle.Group
	t.Cleanup(work.Close)
	p := automaticFixture()
	for _, copyID := range []string{"first", "first", "different"} {
		if got := s.PrepareTracks(context.Background(), work.Start, nil, p, PreparedTrackSource{ReleaseID: copyID}, time.Now().Add(3*time.Second)); len(got) != 0 {
			t.Fatalf("unexpected match for %s: %v", copyID, got)
		}
	}
	if f.searches.Load() != 2 || f.downloads.Load() != 0 {
		t.Fatalf("searches=%d downloads=%d", f.searches.Load(), f.downloads.Load())
	}
}
