package frontend

import "golang.org/x/text/language"

// In playbackErrorLocaleMatcher order.
var liveTVNetworkDeniedText = [...]string{
	"Live TV playback was blocked by the source plugin’s network policy. Review the plugin’s network permissions or install an updated version.",
	"Die Netzwerkrichtlinie des Quell-Plugins hat die Live-TV-Wiedergabe blockiert. Prüfe die Netzwerkberechtigungen des Plugins oder installiere eine neuere Version.",
	"La política de red del complemento de origen bloqueó la reproducción de TV en directo. Revisa sus permisos de red o instala una versión actualizada.",
	"La politique réseau du module source a bloqué la lecture de la TV en direct. Vérifiez ses autorisations réseau ou installez une version à jour.",
	"La politica di rete del plugin sorgente ha bloccato la riproduzione della TV in diretta. Controlla le autorizzazioni di rete o installa una versione aggiornata.",
	"配信元プラグインのネットワークポリシーにより、ライブTVの再生がブロックされました。プラグインのネットワーク権限を確認するか、最新版をインストールしてください。",
	"소스 플러그인의 네트워크 정책에 따라 라이브 TV 재생이 차단되었습니다. 플러그인의 네트워크 권한을 확인하거나 업데이트된 버전을 설치하세요.",
	"Het netwerkbeleid van de bronplug-in heeft live-tv geblokkeerd. Controleer de netwerktoegang van de plug-in of installeer een bijgewerkte versie.",
	"Nettverkspolicyen til kildeprogramtillegget blokkerte avspilling av direktesendt TV. Sjekk nettverkstillatelsene eller installer en nyere versjon.",
	"Zasady sieciowe wtyczki źródłowej zablokowały odtwarzanie telewizji na żywo. Sprawdź uprawnienia sieciowe wtyczki lub zainstaluj nowszą wersję.",
	"A política de rede do plugin de origem bloqueou a reprodução da TV ao vivo. Revise as permissões de rede do plugin ou instale uma versão atualizada.",
	"Сетевая политика плагина источника заблокировала воспроизведение прямого эфира. Проверьте сетевые разрешения плагина или установите обновлённую версию.",
	"Källinsticksprogrammets nätverkspolicy blockerade uppspelningen av direktsänd tv. Kontrollera nätverksbehörigheterna eller installera en uppdaterad version.",
	"Kaynak eklentisinin ağ politikası canlı TV oynatımını engelledi. Eklentinin ağ izinlerini gözden geçirin veya güncel bir sürüm yükleyin.",
	"Мережева політика плагіна джерела заблокувала відтворення прямого ефіру. Перевірте мережеві дозволи плагіна або встановіть оновлену версію.",
	"来源插件的网络策略阻止了直播电视播放。请检查插件的网络权限，或安装更新版本。",
	"來源外掛程式的網路原則封鎖了直播電視播放。請檢查外掛程式的網路權限，或安裝更新版本。",
	"Kildepluginnets netværkspolitik blokerede afspilning af live-tv. Kontrollér netværkstilladelserne, eller installér en opdateret version.",
	"Lähdelaajennuksen verkkokäytäntö esti suoran TV-lähetyksen toiston. Tarkista laajennuksen verkkokäyttöoikeudet tai asenna uudempi versio.",
	"Síťová politika zdrojového pluginu zablokovala přehrávání živé televize. Zkontrolujte síťová oprávnění pluginu nebo nainstalujte novější verzi.",
}

func LiveTVNetworkDeniedMessage(host string, languages ...string) string {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	if host != "" {
		return host + " — " + liveTVNetworkDeniedText[locale]
	}
	return liveTVNetworkDeniedText[locale]
}

// In playbackErrorLocaleMatcher order.
var liveTVPlaybackText = [...]struct{ startTimeout, missing string }{
	{"This channel took too long to start. Try again.", "The provider couldn't find this channel."},
	{"Dieser Sender hat zu lange zum Starten gebraucht. Versuche es erneut.", "Der Anbieter konnte diesen Sender nicht finden."},
	{"Este canal tardó demasiado en empezar. Inténtalo de nuevo.", "El proveedor no encontró este canal."},
	{"Cette chaîne a mis trop de temps à démarrer. Réessayez.", "Le fournisseur n’a pas trouvé cette chaîne."},
	{"Questo canale ha impiegato troppo tempo ad avviarsi. Riprova.", "Il provider non ha trovato questo canale."},
	{"このチャンネルの再生開始に時間がかかりすぎました。もう一度お試しください。", "配信元でこのチャンネルが見つかりませんでした。"},
	{"이 채널을 시작하는 데 시간이 너무 오래 걸렸습니다. 다시 시도하세요.", "제공업체에서 이 채널을 찾을 수 없습니다."},
	{"Het duurde te lang om dit kanaal te starten. Probeer het opnieuw.", "De aanbieder kon dit kanaal niet vinden."},
	{"Det tok for lang tid å starte denne kanalen. Prøv igjen.", "Leverandøren fant ikke denne kanalen."},
	{"Uruchomienie tego kanału trwało zbyt długo. Spróbuj ponownie.", "Dostawca nie znalazł tego kanału."},
	{"Este canal demorou muito para começar. Tente novamente.", "O provedor não encontrou este canal."},
	{"Запуск этого канала занял слишком много времени. Попробуйте снова.", "Поставщик не нашёл этот канал."},
	{"Det tog för lång tid att starta den här kanalen. Försök igen.", "Leverantören kunde inte hitta den här kanalen."},
	{"Bu kanalın açılması çok uzun sürdü. Tekrar deneyin.", "Sağlayıcı bu kanalı bulamadı."},
	{"Запуск цього каналу зайняв надто багато часу. Спробуйте ще раз.", "Постачальник не знайшов цей канал."},
	{"此频道启动时间过长。请重试。", "提供商找不到此频道。"},
	{"此頻道啟動時間過長。請再試一次。", "供應商找不到此頻道。"},
	{"Det tog for lang tid at starte denne kanal. Prøv igen.", "Udbyderen kunne ikke finde denne kanal."},
	{"Tämän kanavan käynnistyminen kesti liian kauan. Yritä uudelleen.", "Palveluntarjoaja ei löytänyt tätä kanavaa."},
	{"Spuštění tohoto kanálu trvalo příliš dlouho. Zkuste to znovu.", "Poskytovatel tento kanál nenašel."},
}

// In playbackErrorLocaleMatcher order.
var scheduledLiveTVText = [...]struct{ noProgramme, startFailed, workerUnavailable string }{
	{"Nothing is scheduled on this channel right now.", "The programme on this channel couldn’t start.", "The server that plays Live TV is unavailable."},
	{"Auf diesem Sender läuft gerade keine geplante Sendung.", "Die Sendung auf diesem Sender konnte nicht gestartet werden.", "Der Server für Live-TV ist nicht verfügbar."},
	{"Ahora mismo no hay nada programado en este canal.", "No se pudo iniciar el programa de este canal.", "El servidor de TV en directo no está disponible."},
	{"Aucun programme n’est prévu sur cette chaîne pour le moment.", "Le programme de cette chaîne n’a pas pu démarrer.", "Le serveur de TV en direct est indisponible."},
	{"In questo momento non è in programma nulla su questo canale.", "Non è stato possibile avviare il programma su questo canale.", "Il server della TV in diretta non è disponibile."},
	{"現在、このチャンネルに番組の予定はありません。", "このチャンネルの番組を再生できませんでした。", "ライブTVを配信するサーバーに接続できません。"},
	{"현재 이 채널에 예정된 프로그램이 없습니다.", "이 채널의 프로그램을 시작할 수 없습니다.", "실시간 TV 서버를 사용할 수 없습니다."},
	{"Er staat op dit moment niets gepland op dit kanaal.", "Het programma op dit kanaal kon niet starten.", "De server voor live-tv is niet beschikbaar."},
	{"Det er ikke planlagt noe på denne kanalen akkurat nå.", "Programmet på denne kanalen kunne ikke starte.", "Serveren for direktesendt TV er utilgjengelig."},
	{"Na tym kanale nie ma teraz zaplanowanego programu.", "Nie udało się uruchomić programu na tym kanale.", "Serwer telewizji na żywo jest niedostępny."},
	{"Não há nada programado neste canal no momento.", "Não foi possível iniciar o programa deste canal.", "O servidor de TV ao vivo está indisponível."},
	{"На этом канале сейчас ничего не запланировано.", "Не удалось запустить передачу на этом канале.", "Сервер прямого эфира недоступен."},
	{"Inget är schemalagt på den här kanalen just nu.", "Programmet på den här kanalen kunde inte starta.", "Servern för direktsänd tv är inte tillgänglig."},
	{"Şu anda bu kanalda planlanmış bir yayın yok.", "Bu kanaldaki program başlatılamadı.", "Canlı TV sunucusu kullanılamıyor."},
	{"На цьому каналі зараз нічого не заплановано.", "Не вдалося запустити програму на цьому каналі.", "Сервер прямого ефіру недоступний."},
	{"此频道目前没有节目安排。", "此频道的节目无法开始播放。", "直播电视服务器暂不可用。"},
	{"此頻道目前沒有節目安排。", "此頻道的節目無法開始播放。", "直播電視伺服器目前無法使用。"},
	{"Der er ikke planlagt noget på denne kanal lige nu.", "Programmet på denne kanal kunne ikke starte.", "Serveren til live-tv er ikke tilgængelig."},
	{"Tälle kanavalle ei ole juuri nyt ohjelmaa.", "Tämän kanavan ohjelmaa ei voitu käynnistää.", "Suoran TV-lähetyksen palvelin ei ole käytettävissä."},
	{"Na tomto kanálu teď není naplánovaný žádný pořad.", "Pořad na tomto kanálu se nepodařilo spustit.", "Server pro živou televizi není dostupný."},
}

// In playbackErrorLocaleMatcher order.
var liveTVGuideFallbackText = [...]struct{ noGuide, unavailable string }{
	{"No guide information", "This channel is unavailable right now."},
	{"Keine Programminformationen", "Dieser Sender ist zurzeit nicht verfügbar."},
	{"Sin información de programación", "Este canal no está disponible en este momento."},
	{"Aucune information sur les programmes", "Cette chaîne est indisponible pour le moment."},
	{"Nessuna informazione sulla programmazione", "Questo canale non è disponibile al momento."},
	{"番組情報がありません", "このチャンネルは現在視聴できません。"},
	{"편성 정보 없음", "지금은 이 채널을 시청할 수 없습니다."},
	{"Geen programmagidsinformatie", "Dit kanaal is momenteel niet beschikbaar."},
	{"Ingen programinformasjon", "Denne kanalen er ikke tilgjengelig akkurat nå."},
	{"Brak informacji o programie", "Ten kanał jest teraz niedostępny."},
	{"Sem informações de programação", "Este canal está indisponível no momento."},
	{"Нет информации о передачах", "Этот канал сейчас недоступен."},
	{"Ingen programinformation", "Den här kanalen är inte tillgänglig just nu."},
	{"Yayın bilgisi yok", "Bu kanal şu anda kullanılamıyor."},
	{"Немає інформації про програми", "Цей канал зараз недоступний."},
	{"没有节目预告", "此频道暂不可用。"},
	{"沒有節目資訊", "此頻道目前無法使用。"},
	{"Ingen programinformation", "Denne kanal er ikke tilgængelig lige nu."},
	{"Ei ohjelmatietoja", "Tämä kanava ei ole juuri nyt käytettävissä."},
	{"Bez informací o pořadech", "Tento kanál právě není dostupný."},
}

func LiveTVNoGuideMessage(languages ...string) string {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	return liveTVGuideFallbackText[locale].noGuide
}

func LiveTVChannelUnavailableMessage(languages ...string) string {
	_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
	return liveTVGuideFallbackText[locale].unavailable
}

func LiveTVPlaybackMessage(code, stage string, languages ...string) string {
	switch {
	case code == "no_current_programme":
		_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
		return scheduledLiveTVText[locale].noProgramme
	case code == "programme_could_not_start":
		_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
		return scheduledLiveTVText[locale].startFailed
	case code == "live_tv_worker_unavailable":
		_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
		return scheduledLiveTVText[locale].workerUnavailable
	case code == "timeout" && stage == "owned_start":
		_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
		return liveTVPlaybackText[locale].startTimeout
	case code == "provider_channel_missing":
		_, locale := language.MatchStrings(playbackErrorLocaleMatcher, languages...)
		return liveTVPlaybackText[locale].missing
	default:
		return ""
	}
}
