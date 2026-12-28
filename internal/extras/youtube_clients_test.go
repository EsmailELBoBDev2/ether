package extras

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestYouTubeClientArgsKeepOnlyPlainNames(t *testing.T) {
	if got := youTubeClientArgs(config.Extras{}); got != nil {
		t.Fatalf("no clients = %q, want yt-dlp's own choice", got)
	}
	cfg := config.Extras{YouTubeClients: []string{" tv_simply", "web_embedded", "mweb;po_token=x", "", "TV"}}
	if got, want := youTubeClientArgs(cfg), []string{"--extractor-args", "youtube:player_client=tv_simply,web_embedded"}; !slices.Equal(got, want) {
		t.Fatalf("youTubeClientArgs = %q, want %q", got, want)
	}
}

// Every YouTube request Ether builds itself names the owner's clients; an
// owner's own argument template is passed as written.
func TestYouTubeClientsReachEveryRequest(t *testing.T) {
	stop := errors.New("stop")
	var got []string
	runner := func(_ context.Context, _ string, args []string) ([]byte, error) {
		got = slices.Clone(args)
		return nil, stop
	}
	clip := Extra{Site: "YouTube", SiteKey: "vKQi3bBA1y8", Source: SourceCommand}
	requests := map[string]func(config.Extras) error{
		"trailer address": func(cfg config.Extras) error {
			_, err := runResolver(t.Context(), cfg, clip, runner, time.Now)
			return err
		},
		"trailer download": func(cfg config.Extras) error {
			s := New(Options{CacheDir: t.TempDir(), Config: func() config.Extras { return cfg }, LookPath: lookOK,
				ThemeFFmpeg: func() string { return "ffmpeg" }, Runner: runner})
			defer s.Close()
			return s.downloadExtra(t.Context(), clip, "unused", 64<<20)
		},
		"theme": func(cfg config.Extras) error {
			s := New(Options{CacheDir: t.TempDir(), Config: func() config.Extras { return cfg }, LookPath: lookOK, Runner: runner})
			defer s.Close()
			return s.fetchResolverTheme(t.Context(), &themeFlight{inputs: themeInputs{name: "Show"}}, cfg, "yt-dlp")
		},
		"import": func(cfg config.Extras) error {
			d := NewDownloader(DownloaderOptions{Config: func() config.Extras { return cfg }, LookPath: lookOK, Runner: runner})
			_, err := d.Download(t.Context(), DownloadRequest{URL: "https://www.youtube.com/watch?v=vKQi3bBA1y8", Kind: "video",
				MaxBytes: 64 << 20, MaxDuration: time.Minute, OutputDir: t.TempDir()})
			return err
		},
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			for _, clients := range [][]string{nil, {"tv_simply", "mweb"}} {
				got = nil
				cfg := config.Extras{Enabled: true, ResolverCommand: "yt-dlp", YouTubeClients: clients}
				if err := request(cfg); err == nil || got == nil {
					t.Fatalf("yt-dlp was not asked: %v", err)
				}
				at := slices.Index(got, "--extractor-args")
				if len(clients) == 0 {
					if at >= 0 {
						t.Fatalf("an empty setting changed the arguments: %q", got)
					}
					continue
				}
				if at < 0 || got[at+1] != "youtube:player_client=tv_simply,mweb" || at > slices.IndexFunc(got, func(a string) bool {
					return strings.Contains(a, "youtube.com/") || strings.HasPrefix(a, "ytsearch1:")
				}) {
					t.Fatalf("clients missing or after the address: %q", got)
				}
			}
			if name == "trailer download" {
				return // never runs with the owner's own template
			}
			cfg := config.Extras{Enabled: true, ResolverCommand: "tool", ResolverArgs: []string{"{url}"}, YouTubeClients: []string{"mweb"}}
			got = nil
			if err := request(cfg); err == nil || len(got) != 1 {
				t.Fatalf("the owner's template was changed: %q, %v", got, err)
			}
		})
	}
}
