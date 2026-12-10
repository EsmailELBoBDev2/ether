package frontend

import (
	"errors"
	"net/http"

	"github.com/braedonsaunders/ether/internal/core"
	"golang.org/x/text/language"
)

type IndexersPausedError = core.IndexersPausedError

const PlaybackCapacityCode = "playback_capacity"

var playbackErrorLocaleMatcher = language.NewMatcher([]language.Tag{
	language.English, language.German, language.Spanish, language.French, language.Italian,
	language.Japanese, language.Korean, language.Dutch, language.MustParse("nb"), language.Polish,
	language.MustParse("pt-BR"), language.Russian, language.Swedish, language.Turkish,
	language.Ukrainian, language.SimplifiedChinese, language.TraditionalChinese,
	language.Danish, language.Finnish, language.Czech,
})

// The order matches playbackErrorLocaleMatcher.
var viewerPlaybackText = [...]struct{ unavailable, version string }{
	{"This title can't play right now. Try again in a few minutes.", "This version can't play right now. Pick another version."},
	{"Dieser Titel kann gerade nicht abgespielt werden. Versuche es in ein paar Minuten erneut.", "Diese Version kann gerade nicht abgespielt werden. Wähle eine andere Version."},
	{"Este título no se puede reproducir ahora. Inténtalo de nuevo en unos minutos.", "Esta versión no se puede reproducir ahora. Elige otra versión."},
	{"Ce titre ne peut pas être lu pour le moment. Réessaie dans quelques minutes.", "Cette version ne peut pas être lue pour le moment. Choisis une autre version."},
	{"Non è possibile riprodurre questo titolo al momento. Riprova tra qualche minuto.", "Non è possibile riprodurre questa versione al momento. Scegline un’altra."},
	{"現在このタイトルを再生できません。数分後にもう一度お試しください。", "現在このバージョンを再生できません。別のバージョンを選んでください。"},
	{"지금은 이 제목을 재생할 수 없습니다. 잠시 후 다시 시도하세요.", "지금은 이 버전을 재생할 수 없습니다. 다른 버전을 선택하세요."},
	{"Deze titel kan nu niet worden afgespeeld. Probeer het over een paar minuten opnieuw.", "Deze versie kan nu niet worden afgespeeld. Kies een andere versie."},
	{"Denne tittelen kan ikke spilles av akkurat nå. Prøv igjen om noen minutter.", "Denne versjonen kan ikke spilles av akkurat nå. Velg en annen versjon."},
	{"Nie można teraz odtworzyć tego tytułu. Spróbuj ponownie za kilka minut.", "Nie można teraz odtworzyć tej wersji. Wybierz inną wersję."},
	{"Não é possível reproduzir este título agora. Tente novamente em alguns minutos.", "Não é possível reproduzir esta versão agora. Escolha outra versão."},
	{"Сейчас это видео нельзя воспроизвести. Повторите попытку через несколько минут.", "Сейчас эту версию нельзя воспроизвести. Выберите другую версию."},
	{"Den här titeln kan inte spelas just nu. Försök igen om några minuter.", "Den här versionen kan inte spelas just nu. Välj en annan version."},
	{"Bu içerik şu anda oynatılamıyor. Birkaç dakika sonra tekrar deneyin.", "Bu sürüm şu anda oynatılamıyor. Başka bir sürüm seçin."},
	{"Зараз цей матеріал не можна відтворити. Спробуйте ще раз за кілька хвилин.", "Зараз цю версію не можна відтворити. Виберіть іншу версію."},
	{"此内容暂时无法播放。请几分钟后重试。", "此版本暂时无法播放。请选择其他版本。"},
	{"此內容暫時無法播放。請幾分鐘後再試。", "此版本暫時無法播放。請選擇其他版本。"},
	{"Denne titel kan ikke afspilles lige nu. Prøv igen om et par minutter.", "Denne version kan ikke afspilles lige nu. Vælg en anden version."},
	{"Tätä nimikettä ei voi toistaa juuri nyt. Yritä uudelleen muutaman minuutin kuluttua.", "Tätä versiota ei voi toistaa juuri nyt. Valitse toinen versio."},
	{"Tento titul teď nelze přehrát. Zkuste to znovu za několik minut.", "Tuto verzi teď nelze přehrát. Vyberte jinou verzi."},
}

func PlaybackUnavailableMessage(languages ...string) string {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	return viewerPlaybackText[locale].unavailable
}

func IndexersPausedMessage(err error, languages ...string) string {
	var paused *core.IndexersPausedError
	if errors.As(err, &paused) {
		return PlaybackUnavailableMessage(languages...)
	}
	return ""
}

func PlaybackSourceProblemText(err error, languages ...string) string {
	_, _, message := PlaybackSourceProblem(err, languages...)
	return message
}

// PlaybackSourceProblem maps internal causes to viewer messages and media response status.
func PlaybackSourceProblem(err error, languages ...string) (code string, status int, message string) {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	text := viewerPlaybackText[locale]
	var pin *core.PinnedReleaseError
	var paused *core.IndexersPausedError
	var throttled *core.DebridThrottleError
	var picked *core.PickedVersionError
	var limit *core.ServerStreamLimitError
	switch {
	case errors.Is(err, core.ErrUnreleased):
		return "title_unreleased", http.StatusConflict, unreleasedMessage(err, locale)
	case errors.As(err, &pin), errors.Is(err, core.ErrReleaseIdentity):
		return "version_unavailable", http.StatusUnprocessableEntity, text.version
	case errors.As(err, &picked), errors.Is(err, core.ErrVersionUnavailable):
		return "version_unavailable", http.StatusConflict, text.version
	case errors.As(err, &limit) && limit.UsenetConnectionsPerStream > 0:
		return PlaybackCapacityCode, http.StatusTooManyRequests, text.unavailable
	case errors.As(err, &paused):
		return "playback_unavailable", http.StatusServiceUnavailable, text.unavailable
	case errors.As(err, &throttled), errors.Is(err, core.ErrBudgetExhausted):
		return "playback_unavailable", http.StatusTooManyRequests, text.unavailable
	case errors.Is(err, core.ErrKindCandidatesRejected), errors.Is(err, core.ErrArchiveUnstreamable),
		errors.Is(err, core.ErrReleaseRejected), errors.Is(err, core.ErrArticleMissing), errors.Is(err, core.ErrArticleCorrupt):
		return "playback_unavailable", http.StatusUnprocessableEntity, text.unavailable
	}
	return "", 0, ""
}

// WritePlaybackSourceProblem serves the shared source diagnostic for media
// protocols with plain-text playback errors.
func WritePlaybackSourceProblem(w http.ResponseWriter, err error, languages ...string) bool {
	code, status, msg := PlaybackSourceProblem(err, languages...)
	if msg == "" {
		return false
	}
	w.Header().Set("X-Ether-Media-Error", code)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, msg, status)
	return true
}

// WriteAppConnectionError reports admission failures before media headers are sent.
func WriteAppConnectionError(w http.ResponseWriter, r *http.Request, err error) {
	if WritePlaybackPending(w, err, r.Header.Get("Accept-Language")) || WritePlaybackSourceProblem(w, err, r.Header.Get("Accept-Language")) {
		return
	}
	var reqLang *RequiredAudioLanguageError
	if errors.As(err, &reqLang) {
		http.Error(w, reqLang.Error(), http.StatusUnprocessableEntity)
		return
	}
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	status := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusUnauthorized
	case errors.Is(err, ErrStreamLimit):
		status = http.StatusTooManyRequests
	}
	http.Error(w, "Playback unavailable", status)
}
