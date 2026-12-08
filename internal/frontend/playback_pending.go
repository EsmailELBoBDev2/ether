package frontend

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"golang.org/x/text/language"
)

var playbackPendingText = [...]struct{ finding, queued, gettingReady string }{
	{"Finding a source…", "Waiting for the download service…", "Getting playback ready…"},
	{"Quelle wird gesucht…", "Warten auf den Download-Dienst…", "Wiedergabe wird vorbereitet…"},
	{"Buscando una fuente…", "Esperando al servicio de descargas…", "Preparando la reproducción…"},
	{"Recherche d’une source…", "En attente du service de téléchargement…", "Préparation de la lecture…"},
	{"Ricerca di una fonte…", "In attesa del servizio di download…", "Preparazione della riproduzione…"},
	{"ソースを検索中…", "ダウンロードサービスの応答を待っています…", "再生を準備中…"},
	{"소스를 찾는 중…", "다운로드 서비스를 기다리는 중…", "재생을 준비하는 중…"},
	{"Een bron zoeken…", "Wachten op de downloadservice…", "Afspelen wordt voorbereid…"},
	{"Leter etter en kilde…", "Venter på nedlastingstjenesten…", "Gjør klart for avspilling…"},
	{"Wyszukiwanie źródła…", "Oczekiwanie na usługę pobierania…", "Przygotowywanie odtwarzania…"},
	{"Buscando uma fonte…", "Aguardando o serviço de download…", "Preparando a reprodução…"},
	{"Поиск источника…", "Ожидание службы загрузки…", "Подготовка к воспроизведению…"},
	{"Letar efter en källa…", "Väntar på nedladdningstjänsten…", "Förbereder uppspelning…"},
	{"Kaynak aranıyor…", "İndirme hizmeti bekleniyor…", "Oynatma hazırlanıyor…"},
	{"Пошук джерела…", "Очікування служби завантаження…", "Підготовка до відтворення…"},
	{"正在查找来源…", "正在等待下载服务…", "正在准备播放…"},
	{"正在尋找來源…", "正在等待下載服務…", "正在準備播放…"},
	{"Søger efter en kilde…", "Venter på downloadtjenesten…", "Gør klar til afspilning…"},
	{"Etsitään lähdettä…", "Odotetaan latauspalvelua…", "Valmistellaan toistoa…"},
	{"Hledá se zdroj…", "Čeká se na službu stahování…", "Připravuje se přehrávání…"},
}

// PlaybackPending describes a retryable media open while a source is being
// found, downloaded or prepared for playback.
func PlaybackPending(err error, languages ...string) (code, message string, seconds int) {
	queued := errors.Is(err, core.ErrDownloadQueued)
	gettingReady := errors.Is(err, core.ErrPrepareSlow)
	switch {
	case queued, errors.Is(err, core.ErrPreparing):
		code, seconds = "preparing", core.PreparingRetrySeconds(err, 5)
	case gettingReady:
		// HTTP Retry-After carries whole seconds.
		code, seconds = "preparation_pending", 1
	case errors.Is(err, core.ErrEncoderPending):
		return "encoder_pending", "Waiting for the previous stream to stop…", 1
	default:
		return "", "", 0
	}
	var override interface{ PlaybackPendingCode() string }
	if errors.As(err, &override) {
		code = override.PlaybackPendingCode()
	}
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	msg := playbackPendingText[locale]
	if queued || errors.Is(err, core.ErrDownloadWaiting) {
		// Keep the provider's queue position ("queued at TorBox behind 3
		// active downloads") so the viewer knows why it is waiting.
		if detail := core.DownloadQueuedDetail(err); detail != "" {
			return code, strings.TrimSuffix(msg.queued, "…") + " (" + detail + ")…", seconds
		}
		return code, msg.queued, seconds
	}
	if gettingReady {
		return code, msg.gettingReady, seconds
	}
	return code, msg.finding, seconds
}

// SetPlaybackRetry sets the media retry headers without choosing a response body.
func SetPlaybackRetry(w http.ResponseWriter, code string, seconds int) {
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("X-Ether-Media-Error", code)
	w.Header().Set("Cache-Control", "no-store")
}

func WritePlaybackPending(w http.ResponseWriter, err error, languages ...string) bool {
	code, msg, seconds := PlaybackPending(err, languages...)
	if seconds == 0 {
		return false
	}
	SetPlaybackRetry(w, code, seconds)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	return true
}
