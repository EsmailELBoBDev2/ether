package stream

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// TestLiveHLSPlaylistMeetsHoldBackMinimums guards the LL-HLS server-control
// values Apple players enforce: HOLD-BACK >= 3 x TARGETDURATION and
// PART-HOLD-BACK >= 3 x PART-TARGET, with every part within PART-TARGET.
func TestLiveHLSPlaylistMeetsHoldBackMinimums(t *testing.T) {
	buf := newLiveHLSBuffer(250*time.Millisecond, 2, 4)
	defer buf.Close()
	srv := httptest.NewServer(buf)
	defer srv.Close()

	buf.SetInit([]byte("ftyp-init-1"))
	now := time.Now()
	for i := 0; i < 6; i++ {
		buf.PublishFragment([]byte("part"), 250*time.Millisecond, now.Add(time.Duration(i)*250*time.Millisecond))
	}
	resp, err := http.Get(srv.URL + "/index.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	playlist := string(body)

	num := func(re string) float64 {
		t.Helper()
		m := regexp.MustCompile(re).FindStringSubmatch(playlist)
		if m == nil {
			t.Fatalf("playlist lacks %s:\n%s", re, playlist)
		}
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	target := num(`#EXT-X-TARGETDURATION:(\d+)`)
	holdBack := num(`HOLD-BACK=([0-9.]+)\n`)
	partTarget := num(`PART-TARGET=([0-9.]+)`)
	partHoldBack := num(`PART-HOLD-BACK=([0-9.]+)`)
	if holdBack < 3*target {
		t.Fatalf("HOLD-BACK %.3f < 3 x TARGETDURATION %.0f", holdBack, target)
	}
	if partHoldBack < 3*partTarget-0.0005 {
		t.Fatalf("PART-HOLD-BACK %.3f < 3 x PART-TARGET %.3f", partHoldBack, partTarget)
	}
	for _, m := range regexp.MustCompile(`#EXT-X-PART:DURATION=([0-9.]+)`).FindAllStringSubmatch(playlist, -1) {
		d, _ := strconv.ParseFloat(m[1], 64)
		if d > partTarget+0.0005 {
			t.Fatalf("part duration %.3f exceeds PART-TARGET %.3f", d, partTarget)
		}
	}
	for _, tag := range []string{"#EXT-X-INDEPENDENT-SEGMENTS", "CAN-BLOCK-RELOAD=YES", "#EXT-X-MAP:URI="} {
		if !regexp.MustCompile(regexp.QuoteMeta(tag)).MatchString(playlist) {
			t.Fatalf("playlist lacks %s:\n%s", tag, playlist)
		}
	}
}
