package app

import (
	"testing"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestPreviewsAheadSpacing(t *testing.T) {
	for on, want := range map[bool]time.Duration{false: 0, true: 10 * time.Second} {
		var c config.Config
		c.Transcode.SeekPreviewsAhead = on
		if got := previewsAheadSpacing(c); got != want {
			t.Errorf("switch %v: %s, want %s", on, got, want)
		}
	}
}
