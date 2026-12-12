package frontend

import (
	"strings"
	"testing"
)

func TestAppendTitleDetailOverview(t *testing.T) {
	details := []TitleDetail{{
		Key: "parents-guide", Title: "Parents Guide", Summary: "Severe violence", Source: "MediaBleach", UpdatedAt: "today",
		Categories: []TitleDetailCategory{
			{Key: "violence", Name: "Violence & Gore", Severity: "Severe", Items: []TitleDetailItem{{Text: "A fight."}, {Text: "The ending.", Spoiler: true}}},
			{Key: "sex", Name: "Sex & Nudity", Severity: "Moderate"},
			{Key: "profanity", Name: "Profanity", Severity: "None"},
			{Key: "frightening", Name: "Frightening", Severity: "Unknown"},
		},
	}}
	got := AppendTitleDetailOverview("A story.\n", details)
	want := "A story.\n\nParents Guide: Severe violence & gore · Moderate sex & nudity"
	if got != want {
		t.Fatalf("overview:\n%q\nwant\n%q", got, want)
	}
	if strings.Contains(got, "ending") || strings.Contains(got, "fight") {
		t.Fatalf("items, including spoilers, must not reach plain-text overviews: %q", got)
	}
	if got := AppendTitleDetailOverview("", details); got != "Parents Guide: Severe violence & gore · Moderate sex & nudity" {
		t.Fatalf("empty overview: %q", got)
	}
	if got := AppendTitleDetailOverview("Keep", nil); got != "Keep" {
		t.Fatalf("no details changed overview: %q", got)
	}
	none := []TitleDetail{{Title: "Parents Guide", Categories: []TitleDetailCategory{{Name: "Profanity", Severity: "None"}}}}
	if got := AppendTitleDetailOverview("Keep", none); got != "Keep" {
		t.Fatalf("all-none detail changed overview: %q", got)
	}
}
