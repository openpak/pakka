package discord

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"pakka/internal/moderation"
	"pakka/internal/store"
)

type warningDelivery struct {
	session   *discordgo.Session
	languages map[string]string
	isStaff   func(guildID, authorID string) bool
}

func (b *Bot) WarningPolicy(st *store.Store, start time.Time, guild, locales string) *moderation.Policy {
	langs := map[string]string{}
	for _, pair := range strings.Split(locales, ",") {
		if id, lang, ok := strings.Cut(pair, "="); ok {
			langs[strings.TrimSpace(id)] = strings.TrimSpace(lang)
		}
	}
	return &moderation.Policy{
		Store:    st,
		Start:    start,
		Guild:    guild,
		Delivery: warningDelivery{session: b.session, languages: langs, isStaff: b.isStaffMember},
	}
}

func (d warningDelivery) Until(c moderation.Case) (time.Time, error) {
	m, err := d.session.GuildMember(c.GuildID, c.AuthorID)
	if err != nil || m.CommunicationDisabledUntil == nil {
		return time.Time{}, err
	}
	return *m.CommunicationDisabledUntil, nil
}
func (d warningDelivery) SetUntil(c moderation.Case, t time.Time) error {
	if t.IsZero() {
		return d.session.GuildMemberTimeout(c.GuildID, c.AuthorID, nil)
	}
	return d.session.GuildMemberTimeout(c.GuildID, c.AuthorID, &t)
}
func (d warningDelivery) DeleteMessage(c moderation.Case) error {
	return d.session.ChannelMessageDelete(c.RoomID, c.MessageID)
}
func (d warningDelivery) Ban(c moderation.Case, reason string) error {
	return d.session.GuildBanCreateWithReason(c.GuildID, c.AuthorID, reason, 0)
}
func (d warningDelivery) Unban(c moderation.Case) error {
	err := d.session.GuildBanDelete(c.GuildID, c.AuthorID)
	var restErr *discordgo.RESTError
	if errors.As(err, &restErr) && restErr.Response != nil && restErr.Response.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}
func (d warningDelivery) IsStaff(c moderation.Case) bool {
	return d.isStaff != nil && d.isStaff(c.GuildID, c.AuthorID)
}
func (d warningDelivery) Notice(c moderation.Case, n moderation.Notice) error {
	dm, err := d.session.UserChannelCreate(c.AuthorID)
	if err != nil {
		return err
	}
	lang := c.Language
	if _, ok := translations[lang]; !ok {
		lang = d.languages[c.RoomID]
	}
	_, err = d.session.ChannelMessageSendComplex(dm.ID, &discordgo.MessageSend{
		Content: warningText(lang, c, n), AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	return err
}

// Only curated text reaches the player. Never echo the excerpt or model output.
type wording struct {
	warning, spam, abuse, piracy, other                    string
	deleted, expires, final, timeout, review               string
	piracyBan, piracyRepeatBan, reversed, unbanned, appeal string
	botSpam1d, botSpam7d, botSpamBan, timeoutReversed      string
}

var translations = map[string]wording{
	"en": {
		warning:         "Chat warning",
		spam:            "Stop sending spam or repeated messages.",
		abuse:           "Stop personal attacks and unwanted contact.",
		piracy:          "Do not request, share, or discuss pirated games, ROMs, keys, or firmware. Another piracy violation will result in a server ban.",
		other:           "Follow the chat rules and keep messages appropriate.",
		deleted:         "Your message was deleted.",
		expires:         "Oldest warning expires",
		final:           "Final warning. Another strike before then means a timeout.",
		timeout:         "Discord timeout requested",
		review:          "Moderators will review possible removal.",
		piracyBan:       "Server ban: sharing, linking, or facilitating pirated games, ROMs, keys, or firmware is not allowed.",
		piracyRepeatBan: "Server ban: repeated piracy violations are not allowed.",
		reversed:        "Warning reversed. This strike no longer counts.",
		unbanned:        "Ban reversed. Your Discord ban has been lifted.",
		appeal:          "Appeal",
		botSpam1d:       "1-day Discord timeout: stop spamming Pakka or flooding support channels. A repeat offence results in a 7-day timeout, and another repeat results in a server ban.",
		botSpam7d:       "7-day Discord timeout: repeated spamming of Pakka or flooding support channels is not allowed. Another repeat offence will result in a permanent server ban.",
		botSpamBan:      "Server ban: repeated spamming of Pakka or flooding support channels is not allowed.",
		timeoutReversed: "Timeout reversed. This strike no longer counts.",
	},
	"es": {
		warning:         "Aviso de chat",
		spam:            "No envíes spam ni mensajes repetidos.",
		abuse:           "Evita los ataques personales y el contacto no deseado.",
		piracy:          "No solicites, compartas ni menciones juegos pirateados, ROMs, claves o firmware. Otra infracción de piratería conllevará una expulsión permanente del servidor.",
		other:           "Respeta las normas del chat y usa lenguaje apropiado.",
		deleted:         "Tu mensaje fue eliminado.",
		expires:         "El aviso más antiguo caduca",
		final:           "Último aviso. Otra infracción antes de esa fecha implica una suspensión.",
		timeout:         "Suspensión de Discord solicitada",
		review:          "El equipo revisará una posible expulsión.",
		piracyBan:       "Expulsión permanente del servidor: no está permitido compartir, enlazar ni facilitar juegos pirateados, ROMs, claves o firmware.",
		piracyRepeatBan: "Expulsión permanente del servidor: no se permiten infracciones repetidas de piratería.",
		reversed:        "Aviso anulado. Ya no cuenta.",
		unbanned:        "Expulsión anulada. Se ha levantado tu bloqueo en Discord.",
		appeal:          "Apelar",
		botSpam1d:       "Suspensión de Discord de 1 día: deja de hacer spam a Pakka o inundar los canales de ayuda. Una reincidencia conlleva una suspensión de 7 días y otra posterior un bloqueo permanente.",
		botSpam7d:       "Suspensión de Discord de 7 días: no está permitido hacer spam repetido a Pakka ni inundar los canales de ayuda. Otra reincidencia conllevará una expulsión permanente del servidor.",
		botSpamBan:      "Expulsión permanente del servidor: no está permitido hacer spam repetido a Pakka ni inundar los canales de ayuda.",
		timeoutReversed: "Suspensión anulada. Esta infracción ya no cuenta.",
	},
	"pt": {
		warning:         "Aviso de chat",
		spam:            "Não envie spam nem mensagens repetidas.",
		abuse:           "Evite ataques pessoais e contato indesejado.",
		piracy:          "Não peça, compartilhe ou mencione jogos pirateados, ROMs, chaves ou firmware. Outra infração de pirataria resultará em banimento do servidor.",
		other:           "Respeite as regras do chat e use linguagem adequada.",
		deleted:         "Sua mensagem foi removida.",
		expires:         "O aviso mais antigo expira",
		final:           "Último aviso. Outra infração antes dessa data implica suspensão.",
		timeout:         "Suspensão no Discord solicitada",
		review:          "A moderação avaliará uma possível expulsão.",
		piracyBan:       "Banimento do servidor: não é permitido compartilhar, enviar links ou facilitar jogos pirateados, ROMs, chaves ou firmware.",
		piracyRepeatBan: "Banimento do servidor: infrações repetidas de pirataria não são permitidas.",
		reversed:        "Aviso anulado. Já não conta.",
		unbanned:        "Banimento anulado. Seu banimento no Discord foi removido.",
		appeal:          "Recorrer",
		botSpam1d:       "Suspensão de 1 dia no Discord: pare de enviar spam para a Pakka ou inundar os canais de suporte. Uma reincidência resulta em suspensão de 7 dias e uma nova reincidência em banimento do servidor.",
		botSpam7d:       "Suspensão de 7 dias no Discord: spam repetido para a Pakka ou inundação de canais de suporte não é permitido. Outra reincidência resultará em banimento permanente do servidor.",
		botSpamBan:      "Banimento do servidor: spam repetido para a Pakka ou inundação de canais de suporte não é permitido.",
		timeoutReversed: "Suspensão anulada. Esta infração não conta mais.",
	},
	"fr": {
		warning:         "Avertissement",
		spam:            "Évitez le spam et les messages répétés.",
		abuse:           "Cessez les attaques personnelles et les contacts non souhaités.",
		piracy:          "Ne demandez pas, ne partagez pas et ne mentionnez pas de jeux piratés, ROM, clés ou firmware. Une autre infraction liée au piratage entraînera un bannissement du serveur.",
		other:           "Respectez les règles et utilisez un langage approprié.",
		deleted:         "Votre message a été supprimé.",
		expires:         "Le premier avertissement expire",
		final:           "Dernier avertissement. Une nouvelle infraction avant cette date entraîne une suspension.",
		timeout:         "Suspension Discord demandée",
		review:          "Les modérateurs examineront une éventuelle exclusion.",
		piracyBan:       "Bannissement du serveur : il est interdit de partager, lier ou faciliter l'accès à des jeux piratés, ROM, clés ou firmware.",
		piracyRepeatBan: "Bannissement du serveur : les infractions répétées liées au piratage sont interdites.",
		reversed:        "Avertissement annulé. Il ne compte plus.",
		unbanned:        "Bannissement annulé. Votre bannissement sur Discord a été levé.",
		appeal:          "Faire appel",
		botSpam1d:       "Suspension Discord de 1 jour : cessez de spammer Pakka ou d'inonder les salons d'aide. Une récidive entraîne une suspension de 7 jours, puis un bannissement du serveur.",
		botSpam7d:       "Suspension Discord de 7 jours : le spam répété de Pakka ou l'inondation des salons d'aide est interdit. Une nouvelle récidive entraînera un bannissement permanent du serveur.",
		botSpamBan:      "Bannissement du serveur : le spam répété de Pakka ou l'inondation des salons d'aide est interdit.",
		timeoutReversed: "Suspension annulée. Cette infraction ne compte plus.",
	},
	"de": {
		warning:         "Chatwarnung",
		spam:            "Bitte sende keinen Spam oder wiederholte Nachrichten.",
		abuse:           "Unterlasse persönliche Angriffe und unerwünschte Kontakte.",
		piracy:          "Frage nicht nach raubkopierten Spielen, ROMs, Schlüsseln oder Firmware und teile sie nicht. Ein weiterer Verstoß gegen das Piraterieverbot führt zu einem Serverbann.",
		other:           "Halte dich an die Chatregeln und achte auf deine Wortwahl.",
		deleted:         "Deine Nachricht wurde gelöscht.",
		expires:         "Die älteste Warnung verfällt",
		final:           "Letzte Warnung. Ein weiterer Verstoß davor führt zu einer Auszeit.",
		timeout:         "Discord-Auszeit beantragt",
		review:          "Das Team prüft einen möglichen Ausschluss.",
		piracyBan:       "Serverbann: Das Teilen, Verlinken oder Bereitstellen von raubkopierten Spielen, ROMs, Schlüsseln oder Firmware ist verboten.",
		piracyRepeatBan: "Serverbann: Wiederholte Verstöße gegen das Piraterieverbot sind nicht erlaubt.",
		reversed:        "Warnung aufgehoben. Sie zählt nicht mehr.",
		unbanned:        "Bann aufgehoben. Deine Sperre auf Discord wurde entfernt.",
		appeal:          "Einspruch",
		botSpam1d:       "1-tägige Discord-Auszeit: Hör auf, Pakka zuzuspammen oder Support-Kanäle zu fluten. Bei Wiederholung folgt eine 7-tägige Auszeit, danach ein Serverbann.",
		botSpam7d:       "7-tägige Discord-Auszeit: Wiederholtes Spammen von Pakka oder Fluten von Support-Kanälen ist nicht erlaubt. Eine weitere Wiederholung führt zu einem dauerhaften Serverbann.",
		botSpamBan:      "Serverbann: Wiederholtes Spammen von Pakka oder Fluten von Support-Kanälen ist nicht erlaubt.",
		timeoutReversed: "Auszeit aufgehoben. Dieser Verstoß zählt nicht mehr.",
	},
	"it": {
		warning:         "Avviso in chat",
		spam:            "Non inviare spam o messaggi ripetuti.",
		abuse:           "Evita attacchi personali e contatti indesiderati.",
		piracy:          "Non richiedere, condividere o menzionare giochi piratati, ROM, chiavi o firmware. Un'altra violazione per pirateria comporterà il ban dal server.",
		other:           "Rispetta le regole e usa un linguaggio appropriato.",
		deleted:         "Il tuo messaggio è stato eliminato.",
		expires:         "Il primo avviso scade",
		final:           "Ultimo avviso. Un’altra infrazione prima di allora comporta una sospensione.",
		timeout:         "Sospensione Discord richiesta",
		review:          "I moderatori valuteranno una possibile espulsione.",
		piracyBan:       "Ban dal server: non è consentito condividere, collegare o facilitare giochi piratati, ROM, chiavi o firmware.",
		piracyRepeatBan: "Ban dal server: le violazioni ripetute per pirateria non sono consentite.",
		reversed:        "Avviso annullato. Non conta più.",
		unbanned:        "Ban annullato. Il tuo ban su Discord è stato rimosso.",
		appeal:          "Ricorso",
		botSpam1d:       "Sospensione Discord di 1 giorno: smetti di fare spam a Pakka o intasare i canali di supporto. Una recidiva comporta 7 giorni di sospensione e un'altra il ban dal server.",
		botSpam7d:       "Sospensione Discord di 7 giorni: lo spam ripetuto verso Pakka o nei canali di supporto non è consentito. Un'ulteriore recidiva comporterà il ban permanente dal server.",
		botSpamBan:      "Ban dal server: lo spam ripetuto verso Pakka o nei canali di supporto non è consentito.",
		timeoutReversed: "Sospensione annullata. Questa violazione non conta più.",
	},
	"ja": {
		warning:         "チャット警告",
		spam:            "スパムや連続投稿をやめてください。",
		abuse:           "個人攻撃や望まれない接触をやめてください。",
		piracy:          "海賊版ゲーム、ROM、キー、ファームウェアを求めたり共有したりしないでください。次回違反した場合はサーバーからBANされます。",
		other:           "チャットルールを守り、適切な発言を心がけてください。",
		deleted:         "該当のメッセージは削除されました。",
		expires:         "最古の警告の有効期限",
		final:           "最終警告です。期限前の再違反でタイムアウトになります。",
		timeout:         "Discordタイムアウト適用",
		review:          "モデレーターが追放の要否を確認します。",
		piracyBan:       "サーバーBAN：海賊版ゲーム、ROM、キー、ファームウェアの共有・リンク・提供は禁止されています。",
		piracyRepeatBan: "サーバーBAN：海賊版に関する繰り返しの違反は禁止されています。",
		reversed:        "警告が取り消されました。この違反は記録から除外されます。",
		unbanned:        "BANが取り消されました。DiscordのBANは解除されました。",
		appeal:          "異議申し立て",
		botSpam1d:       "Discordタイムアウト（1日間）：Pakkaへのスパムやサポートチャンネルの荒らし行為をやめてください。再違反で7日間のタイムアウト、さらに繰り返すとサーバーBANになります。",
		botSpam7d:       "Discordタイムアウト（7日間）：Pakkaへの繰り返しのスパムやサポートチャンネルの荒らし行為は禁止されています。再度違反すると永久サーバーBANになります。",
		botSpamBan:      "サーバーBAN：Pakkaへの繰り返しのスパムやサポートチャンネルの荒らし行為は禁止されています。",
		timeoutReversed: "タイムアウトが取り消されました。この違反は記録から除外されます。",
	},
	"ko": {
		warning:         "채팅 경고",
		spam:            "스팸이나 반복적인 메시지 전송을 중단하세요.",
		abuse:           "인신공격과 원치 않는 연락을 중단하세요.",
		piracy:          "불법 복제 게임, ROM, 키, 펌웨어를 요청하거나 공유하지 마세요. 다시 위반하면 서버에서 차단됩니다.",
		other:           "채팅 규칙을 지키고 적절한 표현을 사용하세요.",
		deleted:         "해당 메시지가 삭제되었습니다.",
		expires:         "가장 오래된 경고 만료",
		final:           "최종 경고입니다. 만료 전에 다시 위반하면 타임아웃이 적용됩니다.",
		timeout:         "Discord 타임아웃 요청됨",
		review:          "운영진이 추방 여부를 검토할 예정입니다.",
		piracyBan:       "서버 차단: 불법 복제 게임, ROM, 키, 펌웨어의 공유, 링크 또는 제공은 허용되지 않습니다.",
		piracyRepeatBan: "서버 차단: 반복적인 불법 복제 위반은 허용되지 않습니다.",
		reversed:        "경고가 취소되었습니다. 이 기록은 더 이상 반영되지 않습니다.",
		unbanned:        "차단이 취소되었습니다. Discord 서버 차단이 해제되었습니다.",
		appeal:          "이의 제기",
		botSpam1d:       "Discord 1일 타임아웃: Pakka 스팸 또는 지원 채널 도배를 중단하세요. 재위반 시 7일 타임아웃, 추가 위반 시 서버에서 차단됩니다.",
		botSpam7d:       "Discord 7일 타임아웃: Pakka에 대한 반복적인 스팸 또는 지원 채널 도배는 허용되지 않습니다. 다시 위반하면 영구 서버 차단됩니다.",
		botSpamBan:      "서버 차단: Pakka에 대한 반복적인 스팸 또는 지원 채널 도배는 허용되지 않습니다.",
		timeoutReversed: "타임아웃이 취소되었습니다. 이 기록은 더 이상 반영되지 않습니다.",
	},
	"zh": {
		warning:         "聊天警告",
		spam:            "请停止发送垃圾信息或刷屏内容。",
		abuse:           "请停止人身攻击和不受欢迎的骚扰。",
		piracy:          "请勿索取、分享或传播盗版游戏、ROM、密钥或固件。再次违规将被服务器封禁。",
		other:           "请遵守聊天规则并保持言辞得当。",
		deleted:         "您的消息已被删除。",
		expires:         "最早警告过期时间",
		final:           "最后警告。在此之前再次违规将触发禁言。",
		timeout:         "已请求 Discord 禁言",
		review:          "版主将审核是否进一步移除成员资格。",
		piracyBan:       "服务器封禁：禁止分享、链接或提供盗版游戏、ROM、密钥或固件。",
		piracyRepeatBan: "服务器封禁：禁止重复违反反盗版规则。",
		reversed:        "警告已撤销，此次记录不再计入。",
		unbanned:        "封禁已撤销，您的 Discord 服务器封禁已解除。",
		appeal:          "申诉",
		botSpam1d:       "Discord 禁言 1 天：请停止对 Pakka 刷屏或在帮助频道发送大量无关内容。再次违规将禁言 7 天，屡犯将被服务器封禁。",
		botSpam7d:       "Discord 禁言 7 天：禁止重复对 Pakka 刷屏或干扰帮助频道。再次违规将被永久封禁。",
		botSpamBan:      "服务器封禁：禁止重复对 Pakka 刷屏或干扰帮助频道。",
		timeoutReversed: "禁言已撤销，此次记录不再计入。",
	},
	"ru": {
		warning:         "Предупреждение в чате",
		spam:            "Прекратите отправлять спам или повторяющиеся сообщения.",
		abuse:           "Прекратите личные нападки и нежелательные контакты.",
		piracy:          "Не запрашивайте, не публикуйте и не обсуждайте пиратские игры, ROM, ключи или прошивки. Повторное нарушение приведёт к бану на сервере.",
		other:           "Соблюдайте правила чата и общайтесь корректно.",
		deleted:         "Ваше сообщение было удалено.",
		expires:         "Срок действия самого старого предупреждения",
		final:           "Последнее предупреждение. Следующее нарушение до этой даты приведёт к тайм-ауту.",
		timeout:         "Запрошен тайм-аут Discord",
		review:          "Модераторы рассмотрят возможность исключения.",
		piracyBan:       "Бан на сервере: распространение, ссылки или помощь в получении пиратских игр, ROM, ключей или прошивок запрещены.",
		piracyRepeatBan: "Бан на сервере: повторные нарушения правил о пиратстве запрещены.",
		reversed:        "Предупреждение отменено. Оно больше не учитывается.",
		unbanned:        "Бан отменён. Блокировка в Discord снята.",
		appeal:          "Апелляция",
		botSpam1d:       "Тайм-аут в Discord на 1 день: прекратите спамить Pakka или флудить в каналах поддержки. Повторное нарушение приведёт к тайм-ауту на 7 дней, а следующее — к бану на сервере.",
		botSpam7d:       "Тайм-аут в Discord на 7 дней: повторный спам Pakka или флуд в каналах поддержки запрещены. Следующее нарушение приведёт к постоянному бану на сервере.",
		botSpamBan:      "Бан на сервере: повторный спам Pakka или флуд в каналах поддержки запрещены.",
		timeoutReversed: "Тайм-аут отменён. Это нарушение больше не учитывается.",
	},
	"pl": {
		warning:         "Ostrzeżenie na czacie",
		spam:            "Przestań wysyłać spam i powtarzające się wiadomości.",
		abuse:           "Zaprzestań ataków osobistych i niechcianego kontaktu.",
		piracy:          "Nie proś o pirackie gry, ROM-y, klucze ani firmware i ich nie udostępniaj. Kolejne naruszenie skutkuje banem na serwerze.",
		other:           "Przestrzegaj zasad czatu i dbaj o kulturę wypowiedzi.",
		deleted:         "Twoja wiadomość została usunięta.",
		expires:         "Najstarsze ostrzeżenie wygasa",
		final:           "Ostatnie ostrzeżenie. Kolejne naruszenie przed tym terminem oznacza wyciszenie.",
		timeout:         "Zlecono wyciszenie na Discordzie",
		review:          "Moderatorzy rozważą dalsze usunięcie z serwera.",
		piracyBan:       "Ban na serwerze: udostępnianie, linkowanie lub ułatwianie dostępu do pirackich gier, ROM-ów, kluczy lub firmware jest zabronione.",
		piracyRepeatBan: "Ban na serwerze: powtarzające się naruszenia zasad dotyczących piractwa są zabronione.",
		reversed:        "Ostrzeżenie cofnięte. Nie jest już brane pod uwagę.",
		unbanned:        "Ban cofnięty. Blokada na Discordzie została zdjęta.",
		appeal:          "Odwołanie",
		botSpam1d:       "Wyciszenie na Discordzie na 1 dzień: przestań spamować Pakkę lub zalewać kanały pomocy. Ponowne naruszenie oznacza 7 dni wyciszenia, a kolejne ban na serwerze.",
		botSpam7d:       "Wyciszenie na Discordzie na 7 dni: ponowne spamowanie Pakki lub zalewanie kanałów pomocy jest zabronione. Kolejne naruszenie skutkuje trwałym banem na serwerze.",
		botSpamBan:      "Ban na serwerze: wielokrotne spamowanie Pakki lub zalewanie kanałów pomocy jest zabronione.",
		timeoutReversed: "Wyciszenie cofnięte. To naruszenie nie jest już brane pod uwagę.",
	},
	"nl": {
		warning:         "Chatwaarschuwing",
		spam:            "Stop met het sturen van spam of herhaalde berichten.",
		abuse:           "Stop met persoonlijke aanvallen en ongewenst contact.",
		piracy:          "Vraag niet om illegale games, ROM's, keys of firmware en deel ze niet. Een volgende overtreding leidt tot een serverban.",
		other:           "Volg de chatregels en houd berichten gepast.",
		deleted:         "Je bericht is verwijderd.",
		expires:         "Oudste waarschuwing verloopt",
		final:           "Laatste waarschuwing. Nog een overtreding hiervoor betekent een time-out.",
		timeout:         "Discord time-out aangevraagd",
		review:          "Moderators beoordelen mogelijke verwijdering.",
		piracyBan:       "Serverban: het delen, linken of faciliteren van illegale games, ROM's, keys of firmware is niet toegestaan.",
		piracyRepeatBan: "Serverban: herhaalde overtredingen rond piraterij zijn niet toegestaan.",
		reversed:        "Waarschuwing ingetrokken. Deze telt niet meer mee.",
		unbanned:        "Ban ingetrokken. Je Discord-ban is opgeheven.",
		appeal:          "Bezwaar",
		botSpam1d:       "Discord time-out van 1 dag: stop met het spammen van Pakka of het overspoelen van hulpkanalen. Herhaling leidt tot een time-out van 7 dagen en daarna een serverban.",
		botSpam7d:       "Discord time-out van 7 dagen: herhaaldelijk spammen van Pakka of overspoelen van hulpkanalen is niet toegestaan. Een volgende herhaling leidt tot een permanente serverban.",
		botSpamBan:      "Serverban: herhaaldelijk spammen van Pakka of overspoelen van hulpkanalen is niet toegestaan.",
		timeoutReversed: "Time-out ingetrokken. Deze overtreding telt niet meer mee.",
	},
	"tr": {
		warning:         "Sohbet uyarısı",
		spam:            "Spam veya tekrarlayan mesajlar göndermeyi bırakın.",
		abuse:           "Kişisel saldırıları ve istenmeyen iletişimi durdurun.",
		piracy:          "Korsan oyun, ROM, anahtar veya firmware istemeyin, paylaşmayın ve tartışmayın. Yeni bir korsanlık ihlali sunucu yasağına yol açar.",
		other:           "Sohbet kurallarına uyun ve mesajlarınızı uygun tutun.",
		deleted:         "Mesajınız silindi.",
		expires:         "En eski uyarının bitişi",
		final:           "Son uyarı. Bu tarihten önce başka bir ihlal zaman aşımına yol açar.",
		timeout:         "Discord zaman aşımı istendi",
		review:          "Moderatörler olası uzaklaştırmayı inceleyecek.",
		piracyBan:       "Sunucu yasağı: korsan oyun, ROM, anahtar veya firmware paylaşmak, bağlantı vermek ya da sağlamak yasaktır.",
		piracyRepeatBan: "Sunucu yasağı: tekrarlanan korsanlık ihlallerine izin verilmez.",
		reversed:        "Uyarı geri alındı. Bu ihlal artık sayılmıyor.",
		unbanned:        "Yasak geri alındı. Discord yasağınız kaldırıldı.",
		appeal:          "İtiraz",
		botSpam1d:       "1 günlük Discord zaman aşımı: Pakka'ya spam yapmayı veya destek kanallarını doldurmayı bırakın. Tekrarında 7 günlük zaman aşımı, bir sonraki tekrarda sunucu yasağı uygulanır.",
		botSpam7d:       "7 günlük Discord zaman aşımı: Pakka'ya tekrarlı spam yapmak veya destek kanallarını doldurmak yasaktır. Yeni bir tekrar kalıcı sunucu yasağına yol açar.",
		botSpamBan:      "Sunucu yasağı: Pakka'ya tekrarlı spam yapmak veya destek kanallarını doldurmak yasaktır.",
		timeoutReversed: "Zaman aşımı geri alındı. Bu ihlal artık sayılmıyor.",
	},
}

func warningText(lang string, c moderation.Case, n moderation.Notice) string {
	t, ok := translations[lang]
	if !ok {
		t = translations["en"]
	}
	var body string
	switch {
	case n.Reversed && n.Banned:
		body = t.unbanned
	case n.Reversed && n.BotSpam:
		body = t.timeoutReversed
	case n.Reversed:
		body = t.reversed
	case n.Banned && n.BotSpam:
		body = t.botSpamBan
		if n.Deleted {
			body += "\n" + t.deleted
		}
	case n.Banned:
		if n.RepeatPiracy {
			body = t.piracyRepeatBan
		} else {
			body = t.piracyBan
		}
		if n.Deleted {
			body += "\n" + t.deleted
		}
	case n.BotSpam:
		if n.BotSpamOffence >= 2 || n.Next >= 7*24*time.Hour {
			body = t.botSpam7d
		} else {
			body = t.botSpam1d
		}
		if n.Deleted {
			body += "\n" + t.deleted
		}
	default:
		reason := t.other
		switch c.Category {
		case "spam":
			reason = t.spam
		case "harassment":
			reason = t.abuse
		case "piracy":
			reason = t.piracy
		}
		body = fmt.Sprintf("%s %d/3 · %s", t.warning, n.Count, reason)
		if n.Deleted {
			body += "\n" + t.deleted
		}
		switch {
		case n.Next > 0:
			body += fmt.Sprintf("\n%s · %d h", t.timeout, int(n.Next.Hours()))
			if n.Review {
				body += "\n" + t.review
			}
		default:
			body += fmt.Sprintf("\n%s <t:%d:F>.", t.expires, n.Expires.Unix())
			if n.Count == 2 {
				body += " " + t.final
			}
		}
	}
	return fmt.Sprintf("**OpenPak** · %s\n%s\nhttps://docs.openpak.org/players/chat-rules/\n%s · https://openpak.org/help · contact@openpak.org", c.ID, body, t.appeal)
}
