// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"pakka/internal/privacy"
	"pakka/internal/tickets"
)

var cardURL = regexp.MustCompile(`(?i)(?:https?://|www\.)\S+`)
var cardMention = regexp.MustCompile(`(?:<[@#][^>]+>|@[A-Za-z0-9._-]+)`)
var cardSecret = regexp.MustCompile(`(?i)\b(?:[a-z0-9_+/=-]{36,}|(?:pin|token|key|password|secret|backup code)\s+(?:is\s+)?\S+)`)

func cardText(s string, limit int) string {
	s = cardURL.ReplaceAllString(s, "[link]")
	s = privacy.Sanitize(RedactWith(s, nil))
	s = cardSecret.ReplaceAllString(s, "[hidden]")
	s = cardMention.ReplaceAllString(s, "[mention]")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return ' '
		}
		switch r {
		case '*', '_', '~', 96, '|', '<', '>', '\\':
			return ' '
		}
		return r
	}, s)
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return string(runes)
}
func shortUTC(t time.Time) string {
	if t.IsZero() {
		return "unknown time"
	}
	return t.UTC().Format("2 Jan · 15:04 UTC")
}
func cardMessage(m *tickets.Message, limit int) string {
	text := cardText(m.Body, limit)
	if text == "" {
		text = "No text supplied."
	}
	if m.AttachmentSize > 0 || m.AttachmentName != "" {
		text += " · Attachment on file"
	}
	return text
}
func describeSupport(result tickets.TicketResult, category string) (string, string) {
	row := result.Ticket
	var first, last, latest *tickets.Message
	count := 0
	for _, m := range result.Messages {
		if m == nil || m.Internal || m.TicketID != row.ID {
			continue
		}
		if !m.Staff {
			if first == nil {
				first = m
			}
			latest = m
		}
		last = m
		count++
	}
	subject := cardText(row.Subject, 68)
	if subject == "" {
		subject = "Support request"
	}
	title := fmt.Sprintf("#%d · %s", row.ID, subject)
	opening := "No player message available."
	if first != nil {
		opening = cardMessage(first, 345)
	}
	lines := []string{opening, fmt.Sprintf("**%s** · Opened %s · %d messages", category, shortUTC(row.CreatedAt), count)}
	if latest != nil && latest != first && latest != last {
		lines = append(lines, "**Player follow-up** · "+shortUTC(latest.CreatedAt)+"\n"+cardMessage(latest, 165))
	}
	if last != nil && last != first {
		who := "Player"
		if last.Staff {
			who = "Pakka"
		}
		lines = append(lines, "**Latest reply · "+who+"** · "+shortUTC(last.CreatedAt)+"\n"+cardMessage(last, 260))
	}
	return title, strings.Join(lines, "\n\n")
}
func (d *fluxDesk) fillCard(ctx context.Context, key string, item *forumItem) error {
	if item.source != "OpenPak" || item.status == "Closed" {
		return nil
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(key, "#"), 10, 64)
	if err != nil || id < 1 {
		return errSupportQueue
	}
	result, err := d.support.client.Get(ctx, id)
	if err != nil || result.Ticket.ID != id || result.Ticket.Status == "closed" {
		return errSupportQueue
	}
	summary := supportSummary(result.Ticket)
	category := summary[strings.LastIndex(summary, " · ")+len(" · "):]
	item.title, item.detail = describeSupport(result, category)
	return nil
}

const forumHelp = "\n\n`!claim` · `!reply message` · `!forward reviewed summary` · `!close`"
