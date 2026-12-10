package frontend

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/braedonsaunders/ether/internal/core"
	"golang.org/x/text/language"
)

type IndexersPausedError = core.IndexersPausedError

const IndexersPausedCode = "indexer_paused"

var playbackErrorLocaleMatcher = language.NewMatcher([]language.Tag{
	language.English, language.German, language.Spanish, language.French, language.Italian,
	language.Japanese, language.Korean, language.Dutch, language.MustParse("nb"), language.Polish,
	language.MustParse("pt-BR"), language.Russian, language.Swedish, language.Turkish,
	language.Ukrainian, language.SimplifiedChinese, language.TraditionalChinese,
	language.Danish, language.Finnish, language.Czech,
})

var indexersPausedText = [...]struct{ noSearch, paused, unnamed string }{
	{"no indexer could be searched: %s", "%s paused (timing out)", "indexer"},
	{"kein Indexer konnte durchsucht werden: %s", "%s pausiert (Zeitüberschreitungen)", "Indexer"},
	{"no se pudo consultar ningún indexador: %s", "%s en pausa (tiempo de espera agotado)", "indexador"},
	{"aucun indexeur n’a pu être interrogé : %s", "%s en pause (délais d’attente dépassés)", "indexeur"},
	{"impossibile interrogare gli indicizzatori: %s", "%s in pausa (timeout)", "indicizzatore"},
	{"インデクサーを検索できませんでした：%s", "%s は一時停止中（タイムアウト）", "インデクサー"},
	{"인덱서를 검색할 수 없습니다: %s", "%s 일시 중지됨 (시간 초과)", "인덱서"},
	{"geen indexer kon worden doorzocht: %s", "%s gepauzeerd (time-outs)", "indexer"},
	{"ingen indekserere kunne søkes i: %s", "%s satt på pause (tidsavbrudd)", "indekserer"},
	{"nie udało się przeszukać żadnego indeksatora: %s", "%s wstrzymany (przekroczono czas oczekiwania)", "indeksator"},
	{"nenhum indexador pôde ser consultado: %s", "%s pausado (tempo limite excedido)", "indexador"},
	{"не удалось выполнить поиск ни в одном индексаторе: %s", "%s приостановлен (превышено время ожидания)", "индексатор"},
	{"ingen indexerare kunde sökas igenom: %s", "%s pausad (tidsgränsen överskrids)", "indexerare"},
	{"hiçbir indeksleyicide arama yapılamadı: %s", "%s duraklatıldı (zaman aşımı)", "indeksleyici"},
	{"не вдалося виконати пошук у жодному індексаторі: %s", "%s призупинено (перевищено час очікування)", "індексатор"},
	{"无法搜索任何索引器：%s", "%s 已暂停（请求超时）", "索引器"},
	{"無法搜尋任何索引器：%s", "%s 已暫停（要求逾時）", "索引器"},
	{"ingen indekser blev søgt: %s", "%s sat på pause (tidsgrænsen overskrides)", "indekser"},
	{"haku ei onnistunut yhdestäkään indeksoijasta: %s", "%s tauolla (aikakatkaisuja)", "indeksoija"},
	{"v žádném indexeru se nepodařilo vyhledat: %s", "%s pozastaven (vypršel časový limit)", "indexer"},
}

// IndexersPausedMessage renders only the structured pause diagnostic. It
// deliberately ignores all transport error text and connection details.
func IndexersPausedMessage(err error, languages ...string) string {
	var paused *core.IndexersPausedError
	if !errors.As(err, &paused) {
		return ""
	}
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	t := indexersPausedText[locale]
	reasons := make([]string, 0, len(paused.Names))
	for _, name := range paused.Names {
		name = core.IndexerDisplayLabel(name)
		if name == "" {
			name = t.unnamed
		}
		reasons = append(reasons, fmt.Sprintf(t.paused, name))
	}
	return fmt.Sprintf(t.noSearch, strings.Join(reasons, ", "))
}

var sourceProblemText = [...]struct{ budget, rejected, namedBudget string }{
	{"Indexer daily limit reached", "No release matched this title", "%s daily limit reached"},
	{"Tageslimit des Indexers erreicht", "Kein Release passte zu diesem Titel", "Tageslimit von %s erreicht"},
	{"Se alcanzó el límite diario del indexador", "Ninguna versión coincidió con este título", "Se alcanzó el límite diario de %s"},
	{"Limite quotidienne de l’indexeur atteinte", "Aucune version ne correspondait à ce titre", "Limite quotidienne de %s atteinte"},
	{"Limite giornaliero dell’indicizzatore raggiunto", "Nessuna versione corrispondeva a questo titolo", "Limite giornaliero di %s raggiunto"},
	{"インデクサーの1日の上限に達しました", "このタイトルに一致するリリースはありません", "%s の1日の上限に達しました"},
	{"인덱서의 일일 한도에 도달했습니다", "이 제목과 일치하는 릴리스가 없습니다", "%s의 일일 한도에 도달했습니다"},
	{"Daglimiet van indexer bereikt", "Geen enkele release kwam overeen met deze titel", "Daglimiet van %s bereikt"},
	{"Dagsgrensen for indeksereren er nådd", "Ingen utgivelse samsvarte med denne tittelen", "Dagsgrensen for %s er nådd"},
	{"Osiągnięto dzienny limit indeksatora", "Żadne wydanie nie pasowało do tego tytułu", "Osiągnięto dzienny limit indeksatora %s"},
	{"Limite diário do indexador atingido", "Nenhum lançamento correspondeu a este título", "Limite diário de %s atingido"},
	{"Достигнут дневной лимит индексатора", "Ни один релиз не соответствовал этому названию", "Достигнут дневной лимит индексатора %s"},
	{"Indexeraren har nått sin dagsgräns", "Ingen utgåva matchade den här titeln", "%s har nått sin dagsgräns"},
	{"Dizinleyicinin günlük sınırına ulaşıldı", "Bu başlıkla eşleşen bir sürüm bulunamadı", "%s için günlük sınıra ulaşıldı"},
	{"Досягнуто денного ліміту індексатора", "Жоден реліз не відповідав цій назві", "Досягнуто денного ліміту індексатора %s"},
	{"已达到索引器的每日限额", "没有发行版本与此标题匹配", "%s 已达到每日限额"},
	{"已達索引器的每日限額", "沒有發行版本與此標題相符", "%s 已達到每日限額"},
	{"Indekserens daglige grænse er nået", "Ingen udgivelse matchede denne titel", "Den daglige grænse for %s er nået"},
	{"Indeksoijan päivittäinen raja on saavutettu", "Yksikään julkaisu ei vastannut tätä nimikettä", "%s on saavuttanut päivittäisen rajansa"},
	{"Byl dosažen denní limit indexeru", "Žádné vydání neodpovídalo tomuto titulu", "Byl dosažen denní limit indexeru %s"},
}

type playbackProblemReasoner interface {
	PlaybackProblemReason() core.PlaybackRejectionReason
}

// PlaybackProblemDetail maps recognized rejection reasons to fixed client
// text. Plugin-supplied strings belong in diagnostics, outside this response.
func PlaybackProblemDetail(err error) string {
	var reason playbackProblemReasoner
	if errors.Is(err, core.ErrKindCandidatesRejected) && errors.As(err, &reason) {
		switch reason.PlaybackProblemReason() {
		case core.PlaybackRejectionSceneDateMismatch:
			return "No indexed release matched this scene's date."
		}
	}
	return ""
}

// PlaybackSourceProblemText adds safe structured detail for protocols whose
// error field has room for more than the single localized summary line.
func PlaybackSourceProblemText(err error, languages ...string) string {
	_, _, message := PlaybackSourceProblem(err, languages...)
	if message == "" {
		return ""
	}
	if detail := PlaybackProblemDetail(err); detail != "" {
		return message + ": " + detail
	}
	return message
}

var debridThrottledText = [...]string{
	"%s asked Ether to slow down",
	"%s hat Ether gebeten, weniger Anfragen zu senden",
	"%s pidió a Ether que redujera el ritmo de solicitudes",
	"%s a demandé à Ether de ralentir ses requêtes",
	"%s ha chiesto a Ether di rallentare le richieste",
	"%s が Ether にリクエストの頻度を下げるよう求めました",
	"%s에서 Ether에 요청 빈도를 낮추라고 요청했습니다",
	"%s heeft Ether gevraagd minder verzoeken te sturen",
	"%s ba Ether om å sende færre forespørsler",
	"%s prosi Ether o zmniejszenie częstotliwości żądań",
	"%s pediu ao Ether para reduzir a frequência das requisições",
	"%s попросил Ether снизить частоту запросов",
	"%s bad Ether att skicka färre förfrågningar",
	"%s, Ether’dan istek sıklığını azaltmasını istedi",
	"%s попросив Ether зменшити частоту запитів",
	"%s 要求 Ether 降低请求频率",
	"%s 要求 Ether 降低請求頻率",
	"%s bad Ether om at sende færre anmodninger",
	"%s pyysi Etheriä vähentämään pyyntöjen määrää",
	"%s požádal Ether o snížení počtu požadavků",
}

var pinnedReleaseErrorText = [...]string{
	"The pinned release %q couldn't be opened: %s",
	"Die angeheftete Version %q konnte nicht geöffnet werden: %s",
	"No se pudo abrir la versión fijada %q: %s",
	"Impossible d’ouvrir la version épinglée %q : %s",
	"Impossibile aprire la versione fissata %q: %s",
	"固定したリリース %q を開けませんでした：%s",
	"고정한 릴리스 %q을(를) 열 수 없습니다: %s",
	"De vastgezette versie %q kon niet worden geopend: %s",
	"Kunne ikke åpne den festede utgivelsen %q: %s",
	"Nie udało się otworzyć przypiętego wydania %q: %s",
	"Não foi possível abrir a versão fixada %q: %s",
	"Не удалось открыть закреплённую версию %q: %s",
	"Det gick inte att öppna den fästa utgåvan %q: %s",
	"Sabitlenen %q sürümü açılamadı: %s",
	"Не вдалося відкрити закріплену версію %q: %s",
	"无法打开固定的版本 %q：%s",
	"無法開啟固定的版本 %q：%s",
	"Den fastgjorte udgivelse %q kunne ikke åbnes: %s",
	"Kiinnitettyä versiota %q ei voitu avata: %s",
	"Připnutou verzi %q se nepodařilo otevřít: %s",
}

// The order matches playbackErrorLocaleMatcher. English uses the core wording.
var usenetLimitText = [...]string{
	"",
	"Das Usenet-Streamlimit (%d) ist erreicht. Ether erlaubt einen Stream pro %d Usenet-Verbindungen. Beende einen anderen Stream oder lege in den Wiedergabeeinstellungen ein serverweites Limit fest.",
	"Se alcanzó el límite de reproducciones de Usenet (%d). Ether permite una reproducción por cada %d conexiones de Usenet. Detén otra reproducción o establece un límite para todo el servidor en los ajustes de reproducción.",
	"La limite de lectures Usenet (%d) est atteinte. Ether autorise une lecture pour %d connexions Usenet. Arrêtez une autre lecture ou définissez une limite pour le serveur dans les réglages de lecture.",
	"È stato raggiunto il limite di stream Usenet (%d). Ether consente uno stream ogni %d connessioni Usenet. Interrompi un altro stream o imposta un limite per il server nelle impostazioni di riproduzione.",
	"Usenet ストリームの上限（%d 本）に達しました。Ether では Usenet 接続 %d 本につき 1 ストリームを利用できます。別のストリームを停止するか、再生設定でサーバー全体の上限を設定してください。",
	"Usenet 스트림 한도(%d개)에 도달했습니다. Ether에서는 Usenet 연결 %d개당 스트림 1개를 사용할 수 있습니다. 다른 스트림을 중지하거나 재생 설정에서 서버 전체 한도를 설정하세요.",
	"De limiet voor Usenet-streams (%d) is bereikt. Ether staat één stream per %d Usenet-verbindingen toe. Stop een andere stream of stel een serverbrede limiet in bij de afspeelinstellingen.",
	"Grensen for Usenet-strømmer (%d) er nådd. Ether tillater én strøm per %d Usenet-tilkoblinger. Stopp en annen strøm, eller angi en grense for hele serveren i avspillingsinnstillingene.",
	"Osiągnięto limit strumieni Usenetu (%d). Ether zezwala na jeden strumień na %d połączeń z Usenetem. Zatrzymaj inny strumień lub ustaw limit dla całego serwera w ustawieniach odtwarzania.",
	"O limite de reproduções do Usenet (%d) foi atingido. O Ether permite uma reprodução a cada %d conexões do Usenet. Pare outra reprodução ou defina um limite para o servidor nas configurações de reprodução.",
	"Достигнут предел потоков Usenet (%d). Ether разрешает один поток на каждые %d подключений к Usenet. Остановите другой поток или задайте общий предел для сервера в настройках воспроизведения.",
	"Gränsen för Usenet-strömmar (%d) har nåtts. Ether tillåter en ström per %d Usenet-anslutningar. Stoppa en annan ström eller ange en gräns för hela servern i uppspelningsinställningarna.",
	"Usenet yayın sınırına (%d) ulaşıldı. Ether, her %d Usenet bağlantısı için bir yayına izin verir. Başka bir yayını durdurun veya Oynatma ayarlarında sunucu genelinde bir sınır belirleyin.",
	"Досягнуто ліміту потоків Usenet (%d). Ether дозволяє один потік на кожні %d з’єднань з Usenet. Зупиніть інший потік або встановіть ліміт для всього сервера в налаштуваннях відтворення.",
	"Usenet 播放已达到上限（%d 路）。Ether 每 %d 个 Usenet 连接允许一路播放。请停止另一路播放，或在播放设置中设置服务器范围的上限。",
	"Usenet 播放已達上限（%d 路）。Ether 每 %d 個 Usenet 連線允許一路播放。請停止另一路播放，或在播放設定中設定伺服器的整體上限。",
	"Grænsen for Usenet-streams (%d) er nået. Ether tillader én stream pr. %d Usenet-forbindelser. Stop en anden stream, eller sæt en grænse for hele serveren i afspilningsindstillingerne.",
	"Usenet-toistojen enimmäismäärä (%d) on saavutettu. Ether sallii yhden toiston jokaista %d Usenet-yhteyttä kohti. Lopeta toinen toisto tai aseta koko palvelimen raja toistoasetuksissa.",
	"Byl dosažen limit streamů z Usenetu (%d). Ether povoluje jeden stream na každých %d připojení k Usenetu. Zastavte jiný stream nebo v nastavení přehrávání zadejte limit pro celý server.",
}

// In playbackErrorLocaleMatcher order. English uses the core error wording.
var pickedVersionUncachedText = [...]string{
	"",
	"Bei deinen Download-Diensten ist diese Version noch nicht verfügbar. Wähle eine andere Version.",
	"Tus servicios de descarga no tienen una copia lista de esta versión. Elige otra versión.",
	"Tes services de téléchargement n’ont pas de copie prête de cette version. Choisis une autre version.",
	"I tuoi servizi di download non hanno una copia pronta di questa versione. Scegli un’altra versione.",
	"ダウンロードサービスに、このバージョンの再生できるコピーがありません。別のバージョンを選んでください。",
	"다운로드 서비스에 재생할 수 있는 이 버전이 없습니다. 다른 버전을 선택하세요.",
	"Je downloaddiensten hebben geen beschikbare kopie van deze versie. Kies een andere versie.",
	"Nedlastingstjenestene dine har ingen klar kopi av denne versjonen. Velg en annen versjon.",
	"Twoje usługi pobierania nie mają gotowej kopii tej wersji. Wybierz inną wersję.",
	"Seus serviços de download não têm uma cópia pronta desta versão. Escolha outra versão.",
	"В ваших сервисах загрузки нет готовой копии этой версии. Выберите другую версию.",
	"Dina nedladdningstjänster har ingen färdig kopia av den här versionen. Välj en annan version.",
	"İndirme hizmetlerinizde bu sürümün hazır bir kopyası yok. Başka bir sürüm seçin.",
	"У ваших сервісах завантаження немає готової копії цієї версії. Виберіть іншу версію.",
	"你的下载服务没有这个版本的可播放副本。请选择其他版本。",
	"你的下載服務沒有這個版本的可播放副本。請選擇其他版本。",
	"Dine downloadtjenester har ingen klar kopi af denne version. Vælg en anden version.",
	"Latauspalveluissasi ei ole valmista kopiota tästä versiosta. Valitse toinen versio.",
	"Ve vašich stahovacích službách není připravená kopie této verze. Vyberte jinou verzi.",
}

// In playbackErrorLocaleMatcher order.
var releaseIdentityRejectedText = [...]string{
	"The selected version doesn't match this title. Pick another version.",
	"Die ausgewählte Version passt nicht zu diesem Titel. Wähle eine andere Version.",
	"La versión seleccionada no coincide con este título. Elige otra versión.",
	"La version sélectionnée ne correspond pas à ce titre. Choisissez une autre version.",
	"La versione selezionata non corrisponde a questo titolo. Scegli un’altra versione.",
	"選択したバージョンはこのタイトルと一致しません。別のバージョンを選んでください。",
	"선택한 버전이 이 제목과 일치하지 않습니다. 다른 버전을 선택하세요.",
	"De geselecteerde versie komt niet overeen met deze titel. Kies een andere versie.",
	"Den valgte versjonen samsvarer ikke med denne tittelen. Velg en annen versjon.",
	"Wybrana wersja nie pasuje do tego tytułu. Wybierz inną wersję.",
	"A versão selecionada não corresponde a este título. Escolha outra versão.",
	"Выбранная версия не соответствует этому названию. Выберите другую версию.",
	"Den valda versionen matchar inte den här titeln. Välj en annan version.",
	"Seçilen sürüm bu başlıkla eşleşmiyor. Başka bir sürüm seçin.",
	"Вибрана версія не відповідає цій назві. Виберіть іншу версію.",
	"所选版本与此标题不匹配。请选择其他版本。",
	"所選版本與此標題不符。請選擇其他版本。",
	"Den valgte version matcher ikke denne titel. Vælg en anden version.",
	"Valittu versio ei vastaa tätä nimikettä. Valitse toinen versio.",
	"Vybraná verze neodpovídá tomuto titulu. Vyberte jinou verzi.",
}

func indexerBudgetMessage(err error, locale int) string {
	text := sourceProblemText[locale]
	names := core.IndexerBudgetNames(err)
	if len(names) == 0 {
		return text.budget
	}
	for i, name := range names {
		names[i] = fmt.Sprintf(text.namedBudget, name)
	}
	return strings.Join(names, ", ")
}

// PlaybackSourceProblem exposes only localised, credential-free diagnostics.
func PlaybackSourceProblem(err error, languages ...string) (code string, status int, message string) {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	if errors.Is(err, core.ErrUnreleased) {
		return "title_unreleased", http.StatusConflict, unreleasedMessage(err, locale)
	}
	var pin *core.PinnedReleaseError
	if errors.As(err, &pin) {
		return "pinned_release_failed", http.StatusUnprocessableEntity, fmt.Sprintf(pinnedReleaseErrorText[locale], pin.Release, pin.Reason)
	}
	if msg := IndexersPausedMessage(err, languages...); msg != "" {
		return IndexersPausedCode, http.StatusServiceUnavailable, msg
	}
	var throttled *core.DebridThrottleError
	var picked *core.PickedVersionError
	var limit *core.ServerStreamLimitError
	switch {
	case errors.As(err, &limit) && limit.UsenetConnectionsPerStream > 0:
		message := limit.UsenetMessage()
		if format := usenetLimitText[locale]; format != "" {
			message = fmt.Sprintf(format, limit.Limit, limit.UsenetConnectionsPerStream)
		}
		return "usenet_stream_limit", http.StatusTooManyRequests, message
	case errors.As(err, &picked):
		if picked.Uncached && pickedVersionUncachedText[locale] != "" {
			return "version_unavailable", http.StatusConflict, pickedVersionUncachedText[locale]
		}
		return "version_unavailable", http.StatusConflict, picked.Error()
	case errors.As(err, &throttled):
		return "debrid_throttled", http.StatusTooManyRequests, fmt.Sprintf(debridThrottledText[locale], throttled.Provider)
	case errors.Is(err, core.ErrBudgetExhausted):
		return "indexer_budget_exhausted", http.StatusTooManyRequests, indexerBudgetMessage(err, locale)
	case errors.Is(err, core.ErrReleaseIdentity):
		return "release_identity_rejected", http.StatusUnprocessableEntity, releaseIdentityRejectedText[locale]
	case errors.Is(err, core.ErrKindCandidatesRejected):
		return "releases_rejected", http.StatusUnprocessableEntity, sourceProblemText[locale].rejected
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
