package sessions

import (
	"net/url"
	"testing"
)

func TestRequestQueryCredential(t *testing.T) {
	refused := []string{
		"https://ether.example/Videos/1/stream?Static=true&api_key=standing-secret",
		"https://ether.example/Videos/1/stream?ApiKey=standing-secret",
		"https://ether.example/Videos/1/stream?X-Emby-Token=standing-secret",
		"https://ether.example/Videos/1/stream?X-MediaBrowser-Token=standing-secret",
		"https://ether.example/Videos/1/stream?X-Emby-Authorization=MediaBrowser%20Token%3Dsecret",
		"https://ether.example/Videos/1/stream?X-Plex-Token=standing-secret",
		"https://ether.example/Videos/1/stream?Authorization=Bearer+secret",
		"https://ether.example/Videos/1/stream?token=standing-secret",
		"https://ether.example/Videos/1/stream?access_token=standing-secret",
		"https://ether.example/Videos/1/stream?X-Ether-Delivery-Token=grant",
		"https://ether.example/Videos/1/stream?bad=%ZZ",
	}
	for _, raw := range refused {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if !requestQueryCredential(u) {
			t.Errorf("requestQueryCredential(%q) = false, want true", raw)
		}
	}

	allowed := []string{
		"https://ether.example/sessions/media/id/grant/file",
		"https://ether.example/Videos/1/stream?Static=true&MediaSourceId=ms1",
	}
	for _, raw := range allowed {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if requestQueryCredential(u) {
			t.Errorf("requestQueryCredential(%q) = true, want false", raw)
		}
	}
}
