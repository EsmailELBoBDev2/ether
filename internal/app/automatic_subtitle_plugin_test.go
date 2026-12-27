package app

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend"
	"github.com/braedonsaunders/ether/internal/playback"
	"github.com/braedonsaunders/ether/internal/sessions"
	"github.com/braedonsaunders/ether/internal/store"
	"github.com/braedonsaunders/ether/internal/subtitles"
	"github.com/braedonsaunders/ether/internal/trackprefs"
)

// The catalogue does not hold plugin titles, so a lookup for one can only
// fail. It is skipped before the source is leased, and nothing is a warning.
func TestAutomaticSubtitleSkipsPluginTitles(t *testing.T) {
	cfg, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.OpenSubtitles.AutomaticPreferred = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := &App{
		log: slog.New(slog.NewTextHandler(&out, nil)), cfg: cfg, db: store.OpenTest(t),
		subtitles: &subtitles.Service{}, playback: &playback.Manager{}, trackprefs: &trackprefs.Service{},
	}
	a.automaticSubtitleWork(context.Background(), nil, sessions.PlayingSubtitleSession{
		Access: frontend.SessionAccess{Viewer: &core.Viewer{ID: 1}, Protocol: "jellyfin"},
		Item:   core.PluginKey(7),
	})
	if got := out.String(); !strings.Contains(got, "automatic subtitle skipped") || !strings.Contains(got, "reason=plugin_title") || strings.Contains(got, "level=WARN") {
		t.Fatalf("log = %q", got)
	}
}
