package extras

import (
	"context"
	"errors"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestSideClipConfigRunsWithItsOwnCacheWhetherOrNotTrailersAreOn(t *testing.T) {
	got := SideClipConfig(config.Extras{Enabled: false, TrailerCacheMaxBytes: 1 << 30, ResolverCommand: "yt-dlp"})
	if !got.Enabled || got.TrailerCacheMaxBytes != SideClipCacheMaxBytes || got.ResolverCommand != "yt-dlp" {
		t.Fatalf("SideClipConfig = %+v", got)
	}
}

func TestSideClipRefusesAnythingButAYouTubeID(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	for _, id := range []string{"", "short", "../../etc/passwd", "i0M4ARe9v0Y?x=1", "https://youtu.be/i0M4ARe9v0Y"} {
		if _, err := s.SideClip(context.Background(), id); !errors.Is(err, ErrSideClipInvalid) {
			t.Fatalf("SideClip(%q) error = %v, want ErrSideClipInvalid", id, err)
		}
	}
}

func TestSideClipWithoutACacheIsUnavailable(t *testing.T) {
	s := New(Options{Config: func() config.Extras { return SideClipConfig(config.Extras{}) }})
	defer s.Close()
	if _, err := s.SideClip(context.Background(), "i0M4ARe9v0Y"); !errors.Is(err, ErrCacheDisabled) {
		t.Fatalf("SideClip without a cache dir error = %v, want ErrCacheDisabled", err)
	}
}
