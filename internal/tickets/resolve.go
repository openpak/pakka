package tickets

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"pakka/internal/helpforum"
)

// Match whole questions only. The broad Help search and generated forum
// entries are useful for suggestions but cannot authorize a closure.
type answerRule struct {
	pattern      *regexp.Regexp
	slug, answer string
}

func rule(pattern, slug, answer string) answerRule {
	return answerRule{regexp.MustCompile("^(?:" + pattern + ")$"), slug, answer}
}

const game = `(?:(?:my|the|this|a) )?(?:games?|software|mario kart 8 deluxe|mk8d|splatoon [23]|animal crossing new horizons|super smash bros ultimate|minecraft|pico park)`
const how = `(?:how (?:do i|can i|to) |where (?:do i|can i) )?`

var answers = []answerRule{
	rule(`(?:error (?:code )?)?2124-3001|(?:a )?(?:software |game )?update (?:is )?required|`+game+` (?:needs?|requires?) (?:an? )?(?:software )?update|(?:it|my switch|the game) (?:says|tells me) (?:that )?i (?:need|have) to update (?:it|the game|my game)|i (?:need|have) to update (?:the game|my game)|`+how+`update `+game+`(?: on (?:my )?switch)?|(?:it|my switch) says (?:a )?(?:software |game )?update is required`,
		"15-updating-games-eshop", "OpenPak requires the latest game version. Install the latest update for your game, restart it and try going online again."),
	rule(how+`install (?:the )?(?:openpak )?switch patcher|how (?:do i|can i|to) (?:install|set up) openpak on (?:my )?switch`, "01-install-switch-patcher", "Follow this first-time Switch setup walkthrough."),
	rule(how+`update (?:my )?(?:switch firmware|atmosphère|atmosphere)`, "02-update-firmware-atmosphere", "Watch the firmware update walkthrough before you start."),
	rule(`(?:error )?unknown package3`, "03-fix-unknown-package3", "This walkthrough covers the Unknown package3 startup error."),
	rule(`(?:error (?:code )?)?2123-0011`, "04-fix-2123-0011", "This video walks through the checks for error 2123-0011."),
	rule(how+`link (?:my |an? )?openpak account(?: on switch)?|(?:error (?:code )?)?(?:2810-1224|2123-0308)`, "05-link-account-2810-1224", "Follow the account linking steps in this video."),
	rule(`boot configuration changed|hekate conflict`, "06-fix-boot-config-changed", "This walkthrough explains how to check your boot configuration."),
	rule(`(?:error (?:code )?)?2321-4992`, "07-fix-2321-4992", "Check https://status.openpak.org first. If services are online, follow this Switch connection guide."),
	rule(`(?:error (?:code )?)?2618-(?:0201|0006|0513)|(?:how (?:do i|can i|to) fix )?nat type f`, "08-fix-nat-type-f", "This video walks through connection checks for online play."),
	rule(`save data cloud not set up`, "09-fix-cloud-saves-prodkeys", "Follow this cloud save setup guide. Never send anyone your keys."),
	rule(how+`use openpak with (?:hoc|horizon oc)`, "10-openpak-hoc", "This video covers using OpenPak with HOC."),
	rule(how+`(?:uninstall openpak|switch back to nintendo)`, "11-uninstall-black-screen", "Follow these steps to switch back safely."),
	rule(how+`migrate (?:from )?another network to openpak`, "12-migrate-nextendo", "This video covers moving to OpenPak."),
	rule(how+`(?:earn|spend|use) (?:openpak |reward )?points`, "13-openpak-rewards", "This guide shows how to earn and spend OpenPak points."),
	rule(how+`report (?:a )?bug`, "14-report-bug-get-help", "This guide shows what to include in a bug report."),
	rule(`can i play (?:with|against) (?:people|friends|players|my friends) (?:on|using) (?:the )?(?:official (?:network|servers)|nintendo switch online)|does openpak work with nintendo switch online`, "", "No. OpenPak is a separate network. You can play with people who are also using OpenPak.\nhttps://docs.openpak.org/players/faq/"),
	rule(`(?:will|do) my (?:nintendo |official )?friends (?:carry over|transfer)(?: to openpak)?`, "", "No. Add your friends again using their OpenPak friend codes.\nhttps://docs.openpak.org/players/faq/"),
	rule(`(?:my |the )?game (?:is |says )?requestable|what does requestable mean`, "", "A game marked Requestable has no OpenPak server yet. Request it in the Community app or on the titles page.\nhttps://openpak.org/titles"),
}

var greeting = regexp.MustCompile(`^(?:hi|hello|hey)(?: pakka)?[,! ]+`)

func cleaned(s string) string {
	text := strings.Join(strings.Fields(strings.ToLower(s)), " ")
	return strings.Trim(greeting.ReplaceAllString(text, ""), " !?.")
}

var neutralSubject = regexp.MustCompile(`^(?:help|support|question|game|games|game update|game updates|update required|update|switch|nintendo switch|setup|error|network|openpak|video guide|online play|account linking|requestable|friend list|friends|crossplay|switch patcher|nat|rewards|connection|eshop|` + game + `)$`)

func ticketAnswer(ev Event) string {
	t, m := ev.Ticket, ev.Message
	if ev.Type != "opened" || (ev.Source != "app" && ev.Source != "web") {
		return ""
	}
	if t.ID <= 0 || t.Status != "open" || t.Messages != 1 || t.Assignee != "" || t.DiscordThreadID != "" || t.DiscordUserID != "" {
		return ""
	}
	if m == nil || m.ID <= 0 || m.TicketID != t.ID || m.Staff || m.Internal || m.AttachmentName != "" || m.AttachmentType != "" || m.AttachmentSize != 0 {
		return ""
	}
	switch t.Category {
	case "switch", "app", "network", "other", "emulator":
	default:
		return ""
	}
	subject, body := cleaned(t.Subject), cleaned(m.Body)
	if subject == "" || body == "" {
		return ""
	}
	for _, r := range answers {
		matches := r.pattern.MatchString(body) && (neutralSubject.MatchString(subject) || r.pattern.MatchString(subject))
		if !matches && !(r.pattern.MatchString(subject) && (body == "please help" || body == "how do i fix this" || body == "how do i do this")) {
			continue
		}
		answer := r.answer
		if r.slug != "" {
			answer += "\n\nWatch the video guide here\n" + helpforum.VideoURL("", "en", r.slug)
		}
		return answer + "\n\nI’ve closed this ticket. If you still need help, reply here with what you tried and what happened. That reopens it for the support team."
	}
	return ""
}

// ResolveOpening asks the shared ticket store to commit both changes or neither.
func (c *Client) ResolveOpening(ctx context.Context, ev Event) (bool, error) {
	answer, _ := c.guidance(ev)
	if answer == "" {
		return false, nil
	}
	var result ReplyResult
	err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/internal/tickets/%d/resolve-opening", ev.Ticket.ID), map[string]any{"opening_id": ev.Message.ID, "message": answer}, &result)
	if err != nil {
		// A duplicate event or a lost response must not create another staff thread.
		current, readErr := c.Get(ctx, ev.Ticket.ID)
		if readErr == nil && current.Ticket.ID == ev.Ticket.ID && (current.Ticket.Status == "closed" || current.Ticket.DiscordThreadID != "") {
			return true, nil
		}
		return false, err
	}
	return result.Message != nil && result.Message.Staff && !result.Message.Internal && result.Ticket.ID == ev.Ticket.ID, nil
}

// Suggest uses the same eligibility rules as intake without writing a ticket.
func (c *Client) Suggest(subject, category, body string) (string, string) {
	ev := Event{Type: "opened", Source: "web", Ticket: Ticket{ID: 1, Status: "open", Subject: subject, Category: category, Messages: 1}, Message: &Message{ID: 1, TicketID: 1, Body: body}}
	answer, manual := c.guidance(ev)
	if manual != "" {
		return manual, "review"
	}
	if answer == "" {
		return "", ""
	}
	guide := "faq"
	for _, r := range answers {
		if r.slug != "" && strings.Contains(answer, "/"+r.slug+".mp4") {
			guide = r.slug
			break
		}
	}
	text, _, _ := strings.Cut(answer, "\n\nI’ve closed")
	return text, guide
}

func (c *Client) guidance(ev Event) (string, string) {
	answer := ticketAnswer(ev)
	if answer != "" && c.Check != nil {
		if reason := c.Check(cleaned(ev.Ticket.Subject), cleaned(ev.Message.Body), answer); reason != "" {
			return "", reason
		}
	}
	return answer, ""
}
