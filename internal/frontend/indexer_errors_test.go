package frontend

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

type detailedRejection struct{ detail string }

func (e *detailedRejection) Error() string                 { return core.ErrKindCandidatesRejected.Error() }
func (e *detailedRejection) Unwrap() error                 { return core.ErrKindCandidatesRejected }
func (e *detailedRejection) PlaybackProblemDetail() string { return e.detail }

func TestRejectedReleaseGenericMessagesDescribeNoTitleMatch(t *testing.T) {
	languages := []string{
		"en", "de", "es", "fr", "it", "ja", "ko", "nl", "nb", "pl",
		"pt-BR", "ru", "sv", "tr", "uk", "zh-CN", "zh-TW", "da", "fi", "cs",
	}
	want := []string{
		"No release matched this title",
		"Kein Release passte zu diesem Titel",
		"Ninguna versión coincidió con este título",
		"Aucune version ne correspondait à ce titre",
		"Nessuna versione corrispondeva a questo titolo",
		"このタイトルに一致するリリースはありません",
		"이 제목과 일치하는 릴리스가 없습니다",
		"Geen enkele release kwam overeen met deze titel",
		"Ingen utgivelse samsvarte med denne tittelen",
		"Żadne wydanie nie pasowało do tego tytułu",
		"Nenhum lançamento correspondeu a este título",
		"Ни один релиз не соответствовал этому названию",
		"Ingen utgåva matchade den här titeln",
		"Bu başlıkla eşleşen bir sürüm bulunamadı",
		"Жоден реліз не відповідав цій назві",
		"没有发行版本与此标题匹配",
		"沒有發行版本與此標題相符",
		"Ingen udgivelse matchede denne titel",
		"Yksikään julkaisu ei vastannut tätä nimikettä",
		"Žádné vydání neodpovídalo tomuto titulu",
	}
	if len(sourceProblemText) != len(want) || len(languages) != len(want) {
		t.Fatalf("locale counts = text %d, languages %d, want %d", len(sourceProblemText), len(languages), len(want))
	}
	for locale, language := range languages {
		code, _, message := PlaybackSourceProblem(core.ErrKindCandidatesRejected, language)
		if code != "releases_rejected" || message != want[locale] {
			t.Errorf("locale %s rejection = (%q, %q), want (%q, %q)", language, code, message, "releases_rejected", want[locale])
		}
	}
}

func TestPlaybackSourceProblemTextUsesTypedDetailOnly(t *testing.T) {
	err := &detailedRejection{detail: "No indexed release matched this scene's date (2026-11-28)."}
	if got := PlaybackSourceProblemText(err, "en"); got != "No release matched this title: "+err.detail {
		t.Fatalf("detailed rejection text = %q", got)
	}
	plain := errors.New("No indexed release matched this scene's date with token=secret")
	if got := PlaybackProblemDetail(plain); got != "" {
		t.Fatalf("untyped error text became client detail: %q", got)
	}
	unsafe := &detailedRejection{detail: "https://user:password@example.invalid/path?token=secret " + strings.Repeat("x", 600)}
	if got := PlaybackProblemDetail(unsafe); strings.Contains(got, "example.invalid") ||
		strings.Contains(got, "password") || strings.Contains(got, "secret") || len(got) > 512 {
		t.Fatalf("typed detail was not defensively scrubbed and capped: %q", got)
	}
	w := httptest.NewRecorder()
	if !WritePlaybackSourceProblem(w, err, "en") || strings.TrimSpace(w.Body.String()) != "No release matched this title" {
		t.Fatalf("single-line source problem exposed detail: %q", w.Body.String())
	}
}
