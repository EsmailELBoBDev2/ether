package frontend

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/core"
)

type detailedRejection struct{ reason core.PlaybackRejectionReason }

func (e *detailedRejection) Error() string                                       { return core.ErrKindCandidatesRejected.Error() }
func (e *detailedRejection) Unwrap() error                                       { return core.ErrKindCandidatesRejected }
func (e *detailedRejection) PlaybackProblemReason() core.PlaybackRejectionReason { return e.reason }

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
	budget := errors.Join(
		&core.IndexerBudgetError{Names: []string{"Atlas", "Atlas"}, Cause: core.ErrBudgetExhausted},
		&core.IndexerBudgetError{Names: []string{"\nBeacon"}, Cause: core.ErrBudgetExhausted},
	)
	for _, language := range languages {
		code, status, message := PlaybackSourceProblem(budget, language)
		if code != "indexer_budget_exhausted" || status != http.StatusTooManyRequests ||
			strings.Count(message, "Atlas") != 1 || strings.Count(message, "Beacon") != 1 ||
			strings.ContainsAny(message, "\n%") {
			t.Errorf("locale %s budget = (%q, %d, %q)", language, code, status, message)
		}
	}

	for locale, language := range languages {
		code, _, message := PlaybackSourceProblem(core.ErrKindCandidatesRejected, language)
		if code != "releases_rejected" || message != want[locale] {
			t.Errorf("locale %s rejection = (%q, %q), want (%q, %q)", language, code, message, "releases_rejected", want[locale])
		}
	}
	if len(releaseIdentityRejectedText) != len(languages) {
		t.Fatalf("releaseIdentityRejectedText locales = %d, want %d", len(releaseIdentityRejectedText), len(languages))
	}
	code, status, msg := PlaybackSourceProblem(core.ErrReleaseIdentity, "en")
	if code != "release_identity_rejected" || status != http.StatusUnprocessableEntity || msg != "The selected version doesn't match this title. Pick another version." {
		t.Fatalf("ErrReleaseIdentity = (%q, %d, %q)", code, status, msg)
	}
}

func TestPlaybackSourceProblemTextUsesTypedDetailOnly(t *testing.T) {
	err := &detailedRejection{reason: core.PlaybackRejectionSceneDateMismatch}
	if got := PlaybackSourceProblemText(err, "en"); got != "No release matched this title: No indexed release matched this scene's date." {
		t.Fatalf("detailed rejection text = %q", got)
	}
	plain := errors.New("No indexed release matched this scene's date with token=secret")
	if got := PlaybackProblemDetail(plain); got != "" {
		t.Fatalf("untyped error text became client detail: %q", got)
	}
	unknown := &detailedRejection{reason: core.PlaybackRejectionReason(255)}
	if got := PlaybackProblemDetail(unknown); got != "" {
		t.Fatalf("unknown reason became client detail: %q", got)
	}
	if detail := PlaybackProblemDetail(err); len(detail) > 512 {
		t.Fatalf("client detail exceeds 512 bytes: %q", detail)
	}
	w := httptest.NewRecorder()
	if !WritePlaybackSourceProblem(w, err, "en") || strings.TrimSpace(w.Body.String()) != "No release matched this title" {
		t.Fatalf("single-line source problem exposed detail: %q", w.Body.String())
	}
}
