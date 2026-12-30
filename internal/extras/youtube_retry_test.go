package extras

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

// Every YouTube request Ether builds itself is tried once more as other
// player clients when YouTube takes the server for a bot, and only then.
func TestBotRefusalIsTriedOnceWithOtherClients(t *testing.T) {
	refused := errors.New("extras resolver: exit status 1: ERROR: [youtube] vKQi3bBA1y8: Sign in to confirm you\u2019re not a bot")
	gone := errors.New("extras resolver: exit status 1: ERROR: [youtube] vKQi3bBA1y8: Video unavailable")
	clip := Extra{Site: "YouTube", SiteKey: "vKQi3bBA1y8", Source: SourceCommand}
	requests := map[string]func(config.Extras, CommandRunner) error{
		"trailer address": func(cfg config.Extras, runner CommandRunner) error {
			_, err := runResolver(t.Context(), cfg, clip, runner, time.Now)
			return err
		},
		"trailer download": func(cfg config.Extras, runner CommandRunner) error {
			s := New(Options{CacheDir: t.TempDir(), Config: func() config.Extras { return cfg }, LookPath: lookOK,
				ThemeFFmpeg: func() string { return "ffmpeg" }, Runner: runner})
			defer s.Close()
			return s.downloadExtra(t.Context(), clip, "unused", 64<<20)
		},
		"theme": func(cfg config.Extras, runner CommandRunner) error {
			s := New(Options{CacheDir: t.TempDir(), Config: func() config.Extras { return cfg }, LookPath: lookOK, Runner: runner})
			defer s.Close()
			return s.fetchResolverTheme(t.Context(), &themeFlight{inputs: themeInputs{name: "Show"}}, cfg, "yt-dlp")
		},
		"import": func(cfg config.Extras, runner CommandRunner) error {
			d := NewDownloader(DownloaderOptions{Config: func() config.Extras { return cfg }, LookPath: lookOK, Runner: runner})
			_, err := d.Download(t.Context(), DownloadRequest{URL: "https://www.youtube.com/watch?v=vKQi3bBA1y8", Kind: "video",
				MaxBytes: 64 << 20, MaxDuration: time.Minute, OutputDir: t.TempDir()})
			return err
		},
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			calls := func(cfg config.Extras, answers ...error) [][]string {
				t.Helper()
				var got [][]string
				err := request(cfg, func(_ context.Context, _ string, args []string) ([]byte, error) {
					got = append(got, slices.Clone(args))
					return nil, answers[min(len(got), len(answers))-1]
				})
				if err == nil {
					t.Fatal("the refusal was lost")
				}
				return got
			}
			own := config.Extras{Enabled: true, ResolverCommand: "yt-dlp"}
			// The second answer is final, whether it is a refusal or not.
			for _, second := range []error{refused, gone} {
				got := calls(own, refused, second)
				if len(got) != 2 {
					t.Fatalf("yt-dlp was asked %d times, want 2", len(got))
				}
				if slices.Contains(got[0], "--extractor-args") {
					t.Fatalf("the first request changed: %q", got[0])
				}
				if want := slices.Concat(youTubeRetryArgs, got[0]); !slices.Equal(got[1], want) {
					t.Fatalf("second request = %q, want %q", got[1], want)
				}
			}
			if got := calls(own, gone); len(got) != 1 {
				t.Fatalf("another failure was tried %d times", len(got))
			}
			if name == "trailer download" {
				return // never runs with the owner's own template
			}
			template := config.Extras{Enabled: true, ResolverCommand: "tool", ResolverArgs: []string{"{url}"}}
			if got := calls(template, refused); len(got) != 1 {
				t.Fatalf("the owner's template was tried %d times", len(got))
			}
		})
	}
}

func TestBotRefusalSecondTryAnswers(t *testing.T) {
	clip := Extra{Site: "YouTube", SiteKey: "vKQi3bBA1y8", Source: SourceCommand}
	calls := 0
	got, err := runResolver(t.Context(), config.Extras{Enabled: true, ResolverCommand: "yt-dlp"}, clip,
		func(context.Context, string, []string) ([]byte, error) {
			if calls++; calls == 1 {
				return nil, errors.New("Sign in to confirm you're not a bot")
			}
			return []byte("https://video.example/v.mp4\n"), nil
		}, time.Now)
	if err != nil || got.URL != "https://video.example/v.mp4" || calls != 2 {
		t.Fatalf("resolved %+v after %d calls, err = %v", got, calls, err)
	}
}
