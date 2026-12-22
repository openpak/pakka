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

	// DefaultSupportURL is the signed-in support ticket page.
	DefaultSupportURL = "https://openpak.org/help"
)

// Language describes one Community Help Forum language and its localized labels.
type Language struct {
	Code           string // en, es, pt, de, fr, it, ja, ko, pl, nl, ru
	Name           string // English, Spanish, Portuguese, ...
	NativeName     string // English, Español, Português, ...
	HelpChannel    string // help, ayuda, ajuda, hilfe, aide, aiuto, ヘルプ, 도움말, pomoc, hulp, помощь
	VideoLang      string // language code available in /media/guides/videos/<lang>/ (ru falls back to en)
	VideoLabel     string
	StillStuck     string
	VideoNoteForRU string
}

// Languages lists all 11 Community Help Forum languages in deterministic order.
var Languages = []Language{
	{
		Code: "en", Name: "English", NativeName: "English", HelpChannel: "help", VideoLang: "en",
		VideoLabel: "Video guide",
		StillStuck: "Still stuck after checking? Reply here with your console/emulator, firmware, and exact error code, or open a ticket at https://openpak.org/help.",
	},
	{
		Code: "es", Name: "Spanish", NativeName: "Español", HelpChannel: "ayuda", VideoLang: "es",
		VideoLabel: "Videoguía",
		StillStuck: "¿Sigues con el problema? Responde aquí con tu consola/emulador, versión y código de error, o abre un ticket en https://openpak.org/help.",
	},
	{
		Code: "pt", Name: "Portuguese", NativeName: "Português", HelpChannel: "ajuda", VideoLang: "pt",
		VideoLabel: "Guia em vídeo",
		StillStuck: "Ainda precisa de ajuda? Responda aqui com seu console/emulador, firmware e código de erro exato, ou abra um ticket em https://openpak.org/help.",
	},
	{
		Code: "de", Name: "German", NativeName: "Deutsch", HelpChannel: "hilfe", VideoLang: "de",
		VideoLabel: "Video-Guide",
		StillStuck: "Besteht das Problem weiter? Antworte hier mit Konsole/Emulator, Firmware und Fehlercode oder öffne ein Ticket unter https://openpak.org/help.",
	},
	{
		Code: "fr", Name: "French", NativeName: "Français", HelpChannel: "aide", VideoLang: "fr",
		VideoLabel: "Guide vidéo",
		StillStuck: "Toujours bloqué ? Répondez ici avec votre console/émulateur, version et code d’erreur, ou ouvrez un ticket sur https://openpak.org/help.",
	},
	{
		Code: "it", Name: "Italian", NativeName: "Italiano", HelpChannel: "aiuto", VideoLang: "it",
		VideoLabel: "Guida video",
		StillStuck: "Ancora bloccato? Rispondi qui con console/emulatore, firmware e codice errore, oppure apri un ticket su https://openpak.org/help.",
	},
	{
		Code: "ja", Name: "Japanese", NativeName: "日本語", HelpChannel: "ヘルプ", VideoLang: "ja",
		VideoLabel: "動画ガイド",
		StillStuck: "解決しない場合は、機種/エミュレーター・ファームウェア・エラーコードを添えて返信するか、https://openpak.org/help からチケットを作成してください。",
	},
	{
		Code: "ko", Name: "Korean", NativeName: "한국어", HelpChannel: "도움말", VideoLang: "ko",
		VideoLabel: "동영상 가이드",
		StillStuck: "계속 해결되지 않으면 기기/에뮬레이터, 펌웨어, 오류 코드를 답장으로 남기거나 https://openpak.org/help 에서 티켓을 열어주세요.",
	},
	{
		Code: "pl", Name: "Polish", NativeName: "Polski", HelpChannel: "pomoc", VideoLang: "pl",
		VideoLabel: "Poradnik wideo",
		StillStuck: "Problem nadal występuje? Odpisz z nazwą konsoli/emulatora, wersją firmware i kodem błędu lub otwórz zgłoszenie na https://openpak.org/help.",
	},
	{
		Code: "nl", Name: "Dutch", NativeName: "Nederlands", HelpChannel: "hulp", VideoLang: "nl",
		VideoLabel: "Videogids",
		StillStuck: "Kom je er nog niet uit? Reageer hier met je console/emulator, firmware en foutcode of open een ticket op https://openpak.org/help.",
	},
	{
		Code: "ru", Name: "Russian", NativeName: "Русский", HelpChannel: "помощь", VideoLang: "en",
		VideoLabel:     "Видеогайд",
		StillStuck:     "Проблема осталась? Ответьте здесь с указанием консоли/эмулятора, прошивки и кода ошибки или откройте тикет на https://openpak.org/help.",
		VideoNoteForRU: " (видео на английском)",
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
