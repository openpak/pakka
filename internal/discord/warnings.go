package discord

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"pakka/internal/moderation"
	"pakka/internal/store"
)

type warningDelivery struct {
	session   *discordgo.Session
	languages map[string]string
}

func (b *Bot) WarningPolicy(st *store.Store, start time.Time, guild, locales string) *moderation.Policy {
	langs := map[string]string{}
	for _, pair := range strings.Split(locales, ",") {
		if id, lang, ok := strings.Cut(pair, "="); ok {
			langs[strings.TrimSpace(id)] = strings.TrimSpace(lang)
		}
	}
	return &moderation.Policy{Store: st, Start: start, Guild: guild, Delivery: warningDelivery{b.session, langs}}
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
func (d warningDelivery) Notice(c moderation.Case, n moderation.Notice) error {
	dm, err := d.session.UserChannelCreate(c.AuthorID)
	if err != nil {
		return err
	}
	_, err = d.session.ChannelMessageSendComplex(dm.ID, &discordgo.MessageSend{
		Content: warningText(d.languages[c.RoomID], c, n), AllowedMentions: &discordgo.MessageAllowedMentions{},
	})
	return err
}

// Only curated text reaches the player. Never echo the excerpt or model output.
type wording struct {
	warning, spam, abuse, other, expires, final, timeout, review, reversed, appeal string
}

var translations = map[string]wording{
	"en": {"Chat warning", "Stop sending spam or repeated messages.", "Stop personal attacks and unwanted contact.", "Follow the chat rules and keep messages appropriate.", "Oldest warning expires", "Final warning. Another strike before then means a timeout.", "Discord timeout requested", "Moderators will review possible removal.", "Warning reversed. This strike no longer counts.", "Appeal"},
	"es": {"Aviso de chat", "No envíes spam ni mensajes repetidos.", "Evita los ataques personales y el contacto no deseado.", "Respeta las normas del chat y usa lenguaje apropiado.", "El aviso más antiguo caduca", "Último aviso. Otra infracción antes de esa fecha implica una suspensión.", "Suspensión de Discord solicitada", "El equipo revisará una posible expulsión.", "Aviso anulado. Ya no cuenta.", "Apelar"},
	"pt": {"Aviso de chat", "Não envie spam nem mensagens repetidas.", "Evite ataques pessoais e contato indesejado.", "Respeite as regras do chat e use linguagem adequada.", "O aviso mais antigo expira", "Último aviso. Outra infração antes dessa data implica suspensão.", "Suspensão no Discord solicitada", "A moderação avaliará uma possível expulsão.", "Aviso anulado. Já não conta.", "Recorrer"},
	"fr": {"Avertissement", "Évitez le spam et les messages répétés.", "Cessez les attaques personnelles et les contacts non souhaités.", "Respectez les règles et utilisez un langage approprié.", "Le premier avertissement expire", "Dernier avertissement. Une nouvelle infraction avant cette date entraîne une suspension.", "Suspension Discord demandée", "Les modérateurs examineront une éventuelle exclusion.", "Avertissement annulé. Il ne compte plus.", "Faire appel"},
	"de": {"Chatwarnung", "Bitte sende keinen Spam oder wiederholte Nachrichten.", "Unterlasse persönliche Angriffe und unerwünschte Kontakte.", "Halte dich an die Chatregeln und achte auf deine Wortwahl.", "Die älteste Warnung verfällt", "Letzte Warnung. Ein weiterer Verstoß davor führt zu einer Auszeit.", "Discord-Auszeit beantragt", "Das Team prüft einen möglichen Ausschluss.", "Warnung aufgehoben. Sie zählt nicht mehr.", "Einspruch"},
	"it": {"Avviso in chat", "Non inviare spam o messaggi ripetuti.", "Evita attacchi personali e contatti indesiderati.", "Rispetta le regole e usa un linguaggio appropriato.", "Il primo avviso scade", "Ultimo avviso. Un’altra infrazione prima di allora comporta una sospensione.", "Sospensione Discord richiesta", "I moderatori valuteranno una possibile espulsione.", "Avviso annullato. Non conta più.", "Ricorso"},
}

func warningText(lang string, c moderation.Case, n moderation.Notice) string {
	t, ok := translations[lang]
	if !ok {
		t = translations["en"]
	}
	reason := t.other
	switch c.Category {
	case "spam":
		reason = t.spam
	case "harassment":
		reason = t.abuse
	}
	body := fmt.Sprintf("%s %d/3 · %s", t.warning, n.Count, reason)
	switch {
	case n.Reversed:
		body = t.reversed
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
	return fmt.Sprintf("**OpenPak** · %s\n%s\nhttps://docs.openpak.org/players/chat-rules/\n%s · https://openpak.org/help · contact@openpak.org", c.ID, body, t.appeal)
}
