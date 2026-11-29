package subtext

import (
	"strings"
	"testing"
	"time"
)

func TestRenderVTTTreatsControlBytesAsText(t *testing.T) {
	got := RenderVTT([]Cue{{End: time.Second, Text: "<i>A & B</i> --\x02 \x01c.red\x02C\x01/c\x02"}})
	lines := strings.Split(got, "\n")
	if want := "<i>A &amp; B</i> -- c.redC/c"; len(lines) < 4 || lines[3] != want {
		t.Fatalf("VTT = %q, want payload %q", got, want)
	}
}
