package plex

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/url"
	"testing"

	"github.com/HugoSmits86/nativewebp"

	artworkservice "github.com/braedonsaunders/ether/internal/artwork/service"
	"github.com/braedonsaunders/ether/internal/frontend"
)

type musicCoverFixture struct {
	artworkservice.Source
	gif  []byte
	webp []byte
}

func (a musicCoverFixture) List(_ context.Context, req frontend.ArtworkRequest) ([]frontend.Image, bool, error) {
	switch req.Item {
	case kindMusicAlbum().Key:
		return []frontend.Image{
			{Kind: frontend.ImagePoster, Path: "broken"},
			{Kind: frontend.ImagePoster, Path: "alternate"},
		}, true, nil
	case kindMusicArtist().Key:
		if len(a.webp) == 0 {
			return nil, true, nil
		}
		return []frontend.Image{
			{Kind: frontend.ImagePoster, Path: "webp-cover"},
		}, true, nil
	default:
		return nil, true, nil
	}
}

func (a musicCoverFixture) Read(_ context.Context, req frontend.ArtworkRequest, img frontend.Image, _ frontend.ArtworkTransform) ([]byte, string, error) {
	if !req.PluginNetwork {
		return nil, "", frontend.ErrNotFound
	}
	switch {
	case req.Item == kindMusicAlbum().Key && img.Path == "broken":
		return []byte("GIF89a"), "image/gif", nil
	case req.Item == kindMusicAlbum().Key && img.Path == "alternate":
		return a.gif, "application/octet-stream", nil
	case req.Item == kindMusicArtist().Key && img.Path == "webp-cover":
		return a.webp, "image/webp", nil
	default:
		return nil, "", frontend.ErrNotFound
	}
}

func TestPlexMusicPhotoUsesDecodableAlternateEvenWhenItAlreadyFits(t *testing.T) {
	var cover bytes.Buffer
	if err := gif.Encode(&cover, image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{color.RGBA{R: 200, A: 255}}), nil); err != nil {
		t.Fatal(err)
	}
	f := newFixture(func(d *testServerDeps) {
		d.Experience = newKindExperience()
		d.Host.Artwork = musicCoverFixture{gif: cover.Bytes()}
	})
	t.Cleanup(func() { _ = f.srv.Close() })
	for _, client := range []struct{ product, innerOrigin, format, want string }{
		{"Plex for Android (TV)", "https://previous-connection.invalid", "png", "png"},
		{"Plex for Android (Mobile)", "", "", "jpeg"},
		{"Plex for iOS", "http://127.0.0.1:32400", "", "jpeg"},
	} {
		t.Run(client.product, func(t *testing.T) {
			inner := client.innerOrigin + "/library/metadata/" + kindMusicAlbum().Key.String() + "/thumb/1?unused=x%26y"
			q := url.Values{"url": {inner}, "width": {"32"}, "height": {"32"}, "minSize": {"1"}, "upscale": {"0"}}
			if client.format != "" {
				q.Set("format", client.format)
			}
			rec := f.get(t, "/photo/:/transcode?"+q.Encode(), "X-Plex-Product", client.product)
			cfg, format, err := image.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
			if rec.Code != http.StatusOK || err != nil || format != client.want || cfg.Width != 8 || cfg.Height != 8 || rec.Header().Get("Content-Type") != "image/"+client.want {
				t.Fatalf("status=%d content-type=%s format=%s size=%dx%d decode=%v", rec.Code, rec.Header().Get("Content-Type"), format, cfg.Width, cfg.Height, err)
			}
		})
	}
}

func TestPlexDirectMusicCoverNormalizesForMobileAndTV(t *testing.T) {
	var gifCover, webpCover bytes.Buffer
	if err := gif.Encode(&gifCover, image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{color.RGBA{R: 180, G: 90, B: 40, A: 255}}), nil); err != nil {
		t.Fatal(err)
	}
	src := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			src.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	if err := nativewebp.Encode(&webpCover, src, &nativewebp.Options{CompressionLevel: nativewebp.BestSpeed}); err != nil {
		t.Fatal(err)
	}
	f := newFixture(func(d *testServerDeps) {
		d.Experience = newKindExperience()
		d.Host.Artwork = musicCoverFixture{gif: gifCover.Bytes(), webp: webpCover.Bytes()}
	})
	t.Cleanup(func() { _ = f.srv.Close() })

	cases := []struct {
		name    string
		product string
		path    string
		want    string
	}{
		{
			name:    "android tv direct gif alternate",
			product: "Plex for Android (TV)",
			path:    "/library/metadata/" + kindMusicAlbum().Key.String() + "/thumb/1",
			want:    "jpeg",
		},
		{
			name:    "android mobile direct gif alternate",
			product: "Plex for Android (Mobile)",
			path:    "/library/metadata/" + kindMusicAlbum().Key.String() + "/thumb/1",
			want:    "jpeg",
		},
		{
			name:    "ios direct gif alternate",
			product: "Plex for iOS",
			path:    "/library/metadata/" + kindMusicAlbum().Key.String() + "/thumb/1",
			want:    "jpeg",
		},
		{
			name:    "android tv direct webp",
			product: "Plex for Android (TV)",
			path:    "/library/metadata/" + kindMusicArtist().Key.String() + "/thumb/1",
			want:    "jpeg",
		},
		{
			name:    "android mobile direct webp",
			product: "Plex for Android (Mobile)",
			path:    "/library/metadata/" + kindMusicArtist().Key.String() + "/thumb/1",
			want:    "jpeg",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.get(t, tc.path, "X-Plex-Product", tc.product)
			cfg, format, err := image.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
			if rec.Code != http.StatusOK || err != nil || format != tc.want || cfg.Width != 8 || cfg.Height != 8 || rec.Header().Get("Content-Type") != "image/"+tc.want {
				t.Fatalf("status=%d content-type=%s format=%s size=%dx%d decode=%v", rec.Code, rec.Header().Get("Content-Type"), format, cfg.Width, cfg.Height, err)
			}
		})
	}
}

type musicArtFixture struct {
	artworkservice.Source
	png      []byte
	readReqs []frontend.ArtworkRequest
}

func (a *musicArtFixture) List(_ context.Context, req frontend.ArtworkRequest) ([]frontend.Image, bool, error) {
	if req.Item != kindMusicArtist().Key {
		return nil, true, nil
	}
	return []frontend.Image{
		{Kind: frontend.ImageBackdrop, Path: "artist-backdrop"},
	}, true, nil
}

func (a *musicArtFixture) Read(_ context.Context, req frontend.ArtworkRequest, img frontend.Image, _ frontend.ArtworkTransform) ([]byte, string, error) {
	a.readReqs = append(a.readReqs, req)
	if req.Item != kindMusicArtist().Key || img.Kind != frontend.ImageBackdrop || !req.PluginNetwork {
		return nil, "", frontend.ErrNotFound
	}
	return a.png, "image/png", nil
}

func TestPlexPluginMusicArtPassesPluginNetwork(t *testing.T) {
	var backdrop bytes.Buffer
	if err := png.Encode(&backdrop, image.NewRGBA(image.Rect(0, 0, 16, 9))); err != nil {
		t.Fatal(err)
	}
	art := &musicArtFixture{png: backdrop.Bytes()}
	f := newFixture(func(d *testServerDeps) {
		d.Experience = newKindExperience()
		d.Host.Artwork = art
	})
	t.Cleanup(func() { _ = f.srv.Close() })

	artistKey := kindMusicArtist().Key.String()
	for _, tc := range []struct {
		name    string
		product string
		path    string
	}{
		{
			name:    "direct art",
			product: "Plex for Android (TV)",
			path:    "/library/metadata/" + artistKey + "/art/1",
		},
		{
			name:    "direct background",
			product: "Plex for Android (Mobile)",
			path:    "/library/metadata/" + artistKey + "/background/1",
		},
		{
			name:    "transcoded art",
			product: "Plex for Android (TV)",
			path:    "/photo/:/transcode?" + url.Values{"url": {"/library/metadata/" + artistKey + "/art/1"}, "width": {"32"}, "height": {"18"}}.Encode(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(art.readReqs)
			rec := f.get(t, tc.path, "X-Plex-Product", tc.product)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200", rec.Code)
			}
			if len(art.readReqs) <= before {
				t.Fatalf("expected Artwork.Read to be called")
			}
			last := art.readReqs[len(art.readReqs)-1]
			if !last.PluginNetwork {
				t.Fatalf("Artwork.Read PluginNetwork = false, want true")
			}
		})
	}
}
