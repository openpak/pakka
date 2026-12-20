// SPDX-License-Identifier: AGPL-3.0-only

package helpforum

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

const (
	// DefaultMediaBaseURL serves the hosted Community video guides.
	DefaultMediaBaseURL = "https://openpak.org/media/guides"
	// DefaultDownloadsURL is the public OpenPak Community app download page.
	DefaultDownloadsURL = "https://openpak.org/downloads"
	// DefaultSupportURL is the signed-in support ticket page.
	DefaultSupportURL = "https://openpak.org/help"
)

// Language describes one Community Help Forum language and its localized labels.
type Language struct {
	Code            string // en, es, pt, de, fr, it, ja, ko, pl, nl, ru
	Name            string // English, Spanish, Portuguese, ...
	NativeName      string // English, Español, Português, ...
	HelpChannel     string // help, ayuda, ajuda, hilfe, aide, aiuto, ヘルプ, 도움말, pomoc, hulp, помощь
	VideoLang       string // language code available in /media/guides/videos/<lang>/ (ru falls back to en)
	VideoLabel      string
	ForumLabel      string
	AppHint         string
	StillStuck      string
	GuideIntro      string
	ForumOnlyIntro  string
	WatchInApp      string
	ReadInForum     string
	VideoNoteForRU  string
	ForumAddedLabel string
}

// Languages lists all 11 Community Help Forum languages in deterministic order.
var Languages = []Language{
	{
		Code: "en", Name: "English", NativeName: "English", HelpChannel: "help", VideoLang: "en",
		VideoLabel: "Video guide", ForumLabel: "Help forum",
		AppHint:        "Open in the OpenPak Community app (**Troubleshooting → Video guides / Help forum**) — download at https://openpak.org/downloads.",
		StillStuck:     "Still stuck after checking? Reply here with your console/emulator, firmware, and exact error code, or open a ticket at https://openpak.org/help.",
		GuideIntro:     "This is covered in our OpenPak Community **Video guide** and **Help forum**:",
		ForumOnlyIntro: "We have a guide for this in the OpenPak Community **Help forum**:",
		WatchInApp:     "Watch in Community app", ReadInForum: "Read full steps in Help forum",
		ForumAddedLabel: "Added to the Community **Help forum**",
	},
	{
		Code: "es", Name: "Spanish", NativeName: "Español", HelpChannel: "ayuda", VideoLang: "es",
		VideoLabel: "Videoguía", ForumLabel: "Foro de ayuda",
		AppHint:        "Ábrelo en la app OpenPak Community (**Troubleshooting → Videoguías / Foro de ayuda**) — descárgala en https://openpak.org/downloads.",
		StillStuck:     "¿Sigues con el problema? Responde aquí con tu consola/emulador, versión y código de error, o abre un ticket en https://openpak.org/help.",
		GuideIntro:     "Esto ya está cubierto en nuestra **Videoguía** y en el **Foro de ayuda** de OpenPak Community:",
		ForumOnlyIntro: "Tenemos una guía para esto en el **Foro de ayuda** de OpenPak Community:",
		WatchInApp:     "Ver en la app Community", ReadInForum: "Ver pasos en el Foro de ayuda",
		ForumAddedLabel: "Añadido al **Foro de ayuda** de Community",
	},
	{
		Code: "pt", Name: "Portuguese", NativeName: "Português", HelpChannel: "ajuda", VideoLang: "pt",
		VideoLabel: "Guia em vídeo", ForumLabel: "Fórum de ajuda",
		AppHint:        "Abra no app OpenPak Community (**Troubleshooting → Guias em vídeo / Fórum de ajuda**) — baixe em https://openpak.org/downloads.",
		StillStuck:     "Ainda precisa de ajuda? Responda aqui com seu console/emulador, firmware e código de erro exato, ou abra um ticket em https://openpak.org/help.",
		GuideIntro:     "Esse problema já tem solução no nosso **Guia em vídeo** e no **Fórum de ajuda** do OpenPak Community:",
		ForumOnlyIntro: "Temos um guia para isso no **Fórum de ajuda** do OpenPak Community:",
		WatchInApp:     "Assistir no app Community", ReadInForum: "Ver passos no Fórum de ajuda",
		ForumAddedLabel: "Adicionado ao **Fórum de ajuda** do Community",
	},
	{
		Code: "de", Name: "German", NativeName: "Deutsch", HelpChannel: "hilfe", VideoLang: "de",
		VideoLabel: "Video-Guide", ForumLabel: "Hilfeforum",
		AppHint:        "Öffne es in der OpenPak Community App (**Troubleshooting → Video-Guides / Hilfeforum**) — Download unter https://openpak.org/downloads.",
		StillStuck:     "Besteht das Problem weiter? Antworte hier mit Konsole/Emulator, Firmware und Fehlercode oder öffne ein Ticket unter https://openpak.org/help.",
		GuideIntro:     "Dafür gibt es bereits einen **Video-Guide** und einen Beitrag im **Hilfeforum** der OpenPak Community App:",
		ForumOnlyIntro: "Dafür gibt es einen Beitrag im **Hilfeforum** der OpenPak Community App:",
		WatchInApp:     "In der Community-App ansehen", ReadInForum: "Im Hilfeforum lesen",
		ForumAddedLabel: "Zum **Hilfeforum** in Community hinzugefügt",
	},
	{
		Code: "fr", Name: "French", NativeName: "Français", HelpChannel: "aide", VideoLang: "fr",
		VideoLabel: "Guide vidéo", ForumLabel: "Forum d’aide",
		AppHint:        "Ouvrez-le dans l’app OpenPak Community (**Troubleshooting → Guides vidéo / Forum d’aide**) — téléchargement sur https://openpak.org/downloads.",
		StillStuck:     "Toujours bloqué ? Répondez ici avec votre console/émulateur, version et code d’erreur, ou ouvrez un ticket sur https://openpak.org/help.",
		GuideIntro:     "Ce problème est couvert par notre **Guide vidéo** et notre **Forum d’aide** dans l’app OpenPak Community :",
		ForumOnlyIntro: "Un guide est disponible dans le **Forum d’aide** de l’app OpenPak Community :",
		WatchInApp:     "Voir dans l’app Community", ReadInForum: "Lire dans le Forum d’aide",
		ForumAddedLabel: "Ajouté au **Forum d’aide** de Community",
	},
	{
		Code: "it", Name: "Italian", NativeName: "Italiano", HelpChannel: "aiuto", VideoLang: "it",
		VideoLabel: "Guida video", ForumLabel: "Forum di aiuto",
		AppHint:        "Aprilo nell’app OpenPak Community (**Troubleshooting → Guide video / Forum di aiuto**) — scaricala su https://openpak.org/downloads.",
		StillStuck:     "Ancora bloccato? Rispondi qui con console/emulatore, firmware e codice errore, oppure apri un ticket su https://openpak.org/help.",
		GuideIntro:     "Questo problema è già spiegato nella **Guida video** e nel **Forum di aiuto** dell’app OpenPak Community:",
		ForumOnlyIntro: "Abbiamo una guida per questo nel **Forum di aiuto** dell’app OpenPak Community:",
		WatchInApp:     "Guarda nell’app Community", ReadInForum: "Leggi nel Forum di aiuto",
		ForumAddedLabel: "Aggiunto al **Forum di aiuto** di Community",
	},
	{
		Code: "ja", Name: "Japanese", NativeName: "日本語", HelpChannel: "ヘルプ", VideoLang: "ja",
		VideoLabel: "動画ガイド", ForumLabel: "ヘルプフォーラム",
		AppHint:        "OpenPak Community アプリ（**Troubleshooting → Video guides / Help forum**）で開けます — ダウンロード: https://openpak.org/downloads",
		StillStuck:     "解決しない場合は、機種/エミュレーター・ファームウェア・エラーコードを添えて返信するか、https://openpak.org/help からチケットを作成してください。",
		GuideIntro:     "OpenPak Community アプリの**動画ガイド**と**ヘルプフォーラム**に手順があります：",
		ForumOnlyIntro: "OpenPak Community アプリの**ヘルプフォーラム**に手順があります：",
		WatchInApp:     "Community アプリで視聴", ReadInForum: "ヘルプフォーラムで手順を見る",
		ForumAddedLabel: "Community **ヘルプフォーラム**に追加しました",
	},
	{
		Code: "ko", Name: "Korean", NativeName: "한국어", HelpChannel: "도움말", VideoLang: "ko",
		VideoLabel: "동영상 가이드", ForumLabel: "도움말 포럼",
		AppHint:        "OpenPak Community 앱(**Troubleshooting → Video guides / Help forum**)에서 열 수 있습니다 — 다운로드: https://openpak.org/downloads",
		StillStuck:     "계속 해결되지 않으면 기기/에뮬레이터, 펌웨어, 오류 코드를 답장으로 남기거나 https://openpak.org/help 에서 티켓을 열어주세요.",
		GuideIntro:     "OpenPak Community 앱의 **동영상 가이드**와 **도움말 포럼**에 해결 방법이 있습니다:",
		ForumOnlyIntro: "OpenPak Community 앱의 **도움말 포럼**에 해결 방법이 있습니다:",
		WatchInApp:     "Community 앱에서 보기", ReadInForum: "도움말 포럼에서 보기",
		ForumAddedLabel: "Community **도움말 포럼**에 추가되었습니다",
	},
	{
		Code: "pl", Name: "Polish", NativeName: "Polski", HelpChannel: "pomoc", VideoLang: "pl",
		VideoLabel: "Poradnik wideo", ForumLabel: "Forum pomocy",
		AppHint:        "Otwórz w aplikacji OpenPak Community (**Troubleshooting → Video guides / Help forum**) — pobierz na https://openpak.org/downloads.",
		StillStuck:     "Problem nadal występuje? Odpisz z nazwą konsoli/emulatora, wersją firmware i kodem błędu lub otwórz zgłoszenie na https://openpak.org/help.",
		GuideIntro:     "Rozwiązanie znajdziesz w naszym **Poradniku wideo** oraz na **Forum pomocy** w aplikacji OpenPak Community:",
		ForumOnlyIntro: "Rozwiązanie znajdziesz na **Forum pomocy** w aplikacji OpenPak Community:",
		WatchInApp:     "Obejrzyj w aplikacji Community", ReadInForum: "Przeczytaj na Forum pomocy",
		ForumAddedLabel: "Dodano na **Forum pomocy** Community",
	},
	{
		Code: "nl", Name: "Dutch", NativeName: "Nederlands", HelpChannel: "hulp", VideoLang: "nl",
		VideoLabel: "Videogids", ForumLabel: "Helpforum",
		AppHint:        "Open in de OpenPak Community-app (**Troubleshooting → Video guides / Help forum**) — download op https://openpak.org/downloads.",
		StillStuck:     "Kom je er nog niet uit? Reageer hier met je console/emulator, firmware en foutcode of open een ticket op https://openpak.org/help.",
		GuideIntro:     "Hiervoor hebben we een **Videogids** en een bericht in het **Helpforum** van de OpenPak Community-app:",
		ForumOnlyIntro: "Hiervoor staat een handleiding in het **Helpforum** van de OpenPak Community-app:",
		WatchInApp:     "Bekijk in de Community-app", ReadInForum: "Lees in het Helpforum",
		ForumAddedLabel: "Toegevoegd aan het Community **Helpforum**",
	},
	{
		Code: "ru", Name: "Russian", NativeName: "Русский", HelpChannel: "помощь", VideoLang: "en",
		VideoLabel: "Видеогайд", ForumLabel: "Форум помощи",
		AppHint:        "Откройте в приложении OpenPak Community (**Troubleshooting → Video guides / Help forum**) — скачать: https://openpak.org/downloads.",
		StillStuck:     "Проблема осталась? Ответьте здесь с указанием консоли/эмулятора, прошивки и кода ошибки или откройте тикет на https://openpak.org/help.",
		GuideIntro:     "Решение уже есть в нашем **Видеогайде** и на **Форуме помощи** в приложении OpenPak Community:",
		ForumOnlyIntro: "Инструкция есть на **Форуме помощи** в приложении OpenPak Community:",
		WatchInApp:     "Смотреть в приложении Community", ReadInForum: "Открыть на Форуме помощи",
		VideoNoteForRU:  "(видео на английском, инструкция на форуме на русском)",
		ForumAddedLabel: "Добавлено на **Форум помощи** Community",
	},
}

var (
	langByCode    map[string]Language
	langByChannel map[string]Language
	langAliases   map[string]string
)

func init() {
	langByCode = make(map[string]Language, len(Languages))
	langByChannel = make(map[string]Language, len(Languages))
	langAliases = map[string]string{
		"en": "en", "en-us": "en", "en-gb": "en", "english": "en", "help": "en",
		"es": "es", "es-es": "es", "es-la": "es", "spanish": "es", "espanol": "es", "español": "es", "ayuda": "es",
		"pt": "pt", "pt-br": "pt", "pt-pt": "pt", "portuguese": "pt", "portugues": "pt", "português": "pt", "ajuda": "pt",
		"de": "de", "de-de": "de", "german": "de", "deutsch": "de", "hilfe": "de",
		"fr": "fr", "fr-fr": "fr", "french": "fr", "francais": "fr", "français": "fr", "aide": "fr",
		"it": "it", "it-it": "it", "italian": "it", "italiano": "it", "aiuto": "it",
		"ja": "ja", "jp": "ja", "ja-jp": "ja", "japanese": "ja", "日本語": "ja", "ヘルプ": "ja",
		"ko": "ko", "kr": "ko", "ko-kr": "ko", "korean": "ko", "한국어": "ko", "도움말": "ko",
		"pl": "pl", "pl-pl": "pl", "polish": "pl", "polski": "pl", "pomoc": "pl",
		"nl": "nl", "nl-nl": "nl", "dutch": "nl", "nederlands": "nl", "hulp": "nl",
		"ru": "ru", "ru-ru": "ru", "russian": "ru", "русский": "ru", "помощь": "ru",
	}
	for _, l := range Languages {
		langByCode[l.Code] = l
		langByChannel[strings.ToLower(l.HelpChannel)] = l
	}
}

// NormalizeLang maps any ISO code, English/native name, or help channel slug to
// a canonical 2-letter Community language code, defaulting to "en".
func NormalizeLang(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if code, ok := langAliases[s]; ok {
		return code
	}
	if len(s) > 2 {
		if code, ok := langAliases[s[:2]]; ok {
			return code
		}
	}
	return "en"
}

// LookupLang returns metadata for a language code/alias (defaulting to English).
func LookupLang(raw string) Language {
	if l, ok := langByCode[NormalizeLang(raw)]; ok {
		return l
	}
	return langByCode["en"]
}

// LanguageForChannel returns the Language for a Help forum channel slug.
func LanguageForChannel(channel string) (Language, bool) {
	l, ok := langByChannel[strings.ToLower(strings.TrimSpace(channel))]
	return l, ok
}

// DetectMessageLang resolves the reply language from an explicit channel
// language first, falling back to non-Latin script detection or English.
func DetectMessageLang(content, channelLang string) string {
	if strings.TrimSpace(channelLang) != "" {
		return NormalizeLang(channelLang)
	}
	var cyrillic, kana, hangul int
	for _, r := range content {
		switch {
		case unicode.In(r, unicode.Cyrillic):
			cyrillic++
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.In(r, unicode.Hangul):
			hangul++
		}
	}
	switch {
	case kana >= 2:
		return "ja"
	case hangul >= 2:
		return "ko"
	case cyrillic >= 3:
		return "ru"
	default:
		return "en"
	}
}

// VideoURL returns the direct browser-playable MP4 URL for a guide slug and language.
func VideoURL(mediaBase, lang, slug string) string {
	if slug == "" {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(mediaBase), "/")
	if base == "" {
		base = DefaultMediaBaseURL
	}
	l := LookupLang(lang)
	return fmt.Sprintf("%s/videos/%s/%s.mp4", base, l.VideoLang, slug)
}

// AppGuideLink returns the Community app deep link for a video guide.
func AppGuideLink(slug string) string {
	if slug == "" {
		return "openpak://guides"
	}
	return "openpak://guides/" + url.PathEscape(slug)
}

// AppForumLink returns the Community app deep link for a Help forum channel or post.
func AppForumLink(channel string, postID int64) string {
	if channel == "" {
		channel = "help"
	}
	escaped := url.PathEscape(channel)
	if postID > 0 {
		return fmt.Sprintf("openpak://post/%s/%d", escaped, postID)
	}
	return "openpak://channel/" + escaped
}
