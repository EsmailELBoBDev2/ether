package frontend

import (
	"strings"
	"testing"
)

func TestAppendTitleDetailOverview(t *testing.T) {
	details := []TitleDetail{{
		Key: "parents-guide", Title: "Parents Guide", Summary: "Severe violence", Source: "MediaBleach", UpdatedAt: "today",
		Categories: []TitleDetailCategory{{Key: "violence", Name: "Violence & Gore", Severity: "Severe", Items: []TitleDetailItem{
			{Text: "A fight."}, {Text: "The ending.", Spoiler: true}, {Text: "  "},
		}}},
	}}
	got := AppendTitleDetailOverview("A story.\n", details)
	want := "A story.\n\n── Parents Guide ──\nSevere violence\nMediaBleach · Updated today\n\nViolence & Gore — Severe\n• A fight.\n• [Spoiler] The ending."
	if got != want {
		t.Fatalf("overview:\n%q\nwant\n%q", got, want)
	}
	if got := AppendTitleDetailOverview("", details); !strings.HasPrefix(got, "── Parents Guide ──") {
		t.Fatalf("empty overview: %q", got)
	}
	if got := AppendTitleDetailOverview("Keep", nil); got != "Keep" {
		t.Fatalf("no details changed overview: %q", got)
	}
	if got := AppendTitleDetailOverview("Keep", []TitleDetail{{Title: "Empty"}}); got != "Keep" {
		t.Fatalf("detail without categories changed overview: %q", got)
	}
}
