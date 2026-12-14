package livetv

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestStreamRenewalExpiryAndDenial(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	s := testService(t, Options{Now: func() time.Time { return now }})
	s.SetPluginStreamURLAuthorizer(func(ctx context.Context, _ string, _ *url.URL, _ func() bool) (context.Context, bool, error) {
		return ctx, false, nil
	})
	expires := now.Add(40 * time.Second)
	s.SetStreamOpener(func(context.Context, Channel, StreamSource) (OpenedStream, error) {
		return OpenedStream{URL: "https://example.com/live.m3u8", ExpiresAt: expires}, nil
	})
	src := StreamSource{URL: "plugin://probe/stream/tv/1"}
	if _, _, err := s.resolveStreamSource(context.Background(), Channel{}, &src); err != nil {
		t.Fatal(err)
	}
	renewAt := now.Add(32 * time.Second)
	if !src.streamRenewAt.Equal(renewAt) || src.streamRenewalDue(now) || !src.streamRenewalDue(renewAt) {
		t.Fatalf("renewal time = %v, want %v", src.streamRenewAt, renewAt)
	}
	g := &inputGrant{refreshable: true, streamRenewAt: src.streamRenewAt}
	if g.needsStreamRenewal(now) || !g.needsStreamRenewal(renewAt) || (*inputGrant)(nil).needsStreamRenewal(now) {
		t.Fatal("grant renewal date was ignored")
	}
	g.streamDenied.Store(streamAccessExpired(http.StatusForbidden))
	if !g.needsStreamRenewal(now) {
		t.Fatal("provider denial did not trigger renewal")
	}
	g.refreshable = false
	if g.needsStreamRenewal(renewAt) {
		t.Fatal("non-renewable grants must ignore denial and expiry")
	}
	expires = now
	if _, _, err := s.resolveStreamSource(context.Background(), Channel{}, &src); err == nil {
		t.Fatal("accepted an expired stream URL")
	}
}

func TestMatchStreamRenewalWithoutReplay(t *testing.T) {
	const head = "#EXTM3U\n#EXT-X-TARGETDURATION:5\n"
	const segs = "#EXTINF:5,\ns8.ts\n#EXTINF:5,\ns9.ts\n#EXTINF:5,\ns10.ts\n"
	old, ok := parseMediaPlaylist([]byte(head+"#EXT-X-MEDIA-SEQUENCE:8\n#EXT-X-PROGRAM-DATE-TIME:2026-12-14T10:00:00Z\n"+segs), nil)
	if !ok || len(old.segments) != 3 {
		t.Fatal("invalid test playlist")
	}
	last := sourcePosition{segment: old.segments[1], valid: true, hasMSN: true, digest: sha256.Sum256([]byte("s9"))}
	for _, tc := range []struct {
		name, body string
		from       int
		gap        bool
	}{
		{"sequence", "#EXT-X-MEDIA-SEQUENCE:8\n" + segs, 2, false},
		{"PDT after reset", "#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:5,\na.ts\n#EXT-X-PROGRAM-DATE-TIME:2026-12-14T10:00:05Z\n#EXTINF:5,\nb.ts\n#EXTINF:5,\nc.ts\n", 2, false},
		{"same URI after reset", "#EXT-X-MEDIA-SEQUENCE:0\n" + segs, 2, false},
		{"rotated URI after reset", "#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:5,\na.ts\n#EXTINF:5,\nx.ts\n#EXTINF:5,\nb.ts\n", 2, false},
		{"wait for live edge", "#EXTINF:5,\na.ts\n#EXTINF:5,\nb.ts\n", 2, true},
		{"already at edge", "#EXT-X-MEDIA-SEQUENCE:9\n#EXTINF:5,\ns9.ts\n", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := parseMediaPlaylist([]byte(head+tc.body), nil)
			if !ok {
				t.Fatal("invalid test playlist")
			}
			match := matchRenewal(context.Background(), last, m, func(_ context.Context, seg playlistSegment) [sha256.Size]byte {
				if seg.uri == "x.ts" {
					return last.digest
				}
				return [sha256.Size]byte{}
			})
			if match.from != tc.from || match.gap != tc.gap {
				t.Fatalf("splice = %+v, want index %d, gap %t", match, tc.from, tc.gap)
			}
		})
	}
}
