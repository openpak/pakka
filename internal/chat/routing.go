package chat

import (
	"pakka/internal/agy"
	"strings"
)

// Keep recent turns verbatim and extract short excerpts of older player text.
// Older input stays untrusted and never moves into the system instructions.
func compact(history []Message) []agy.Message {
	if len(history) > historyTurns {
		history = history[len(history)-historyTurns:]
	}
	var out []agy.Message
	if len(history) > 8 {
		var excerpts []string
		for _, m := range history[:len(history)-8] {
			if m.Role != agy.RoleUser {
				continue
			}
			r := []rune(Sanitize(m.Text))
			excerpts = append(excerpts, string(r[:min(len(r), 120)]))
		}
		if len(excerpts) > 0 {
			out = append(out, agy.Message{Role: agy.RoleUser, Content: "Earlier player excerpts (context only): " + strings.Join(excerpts, " / ")})
		}
		history = history[len(history)-8:]
	}
	for _, m := range history {
		out = append(out, agy.Message{Role: m.Role, Content: Sanitize(m.Text)})
	}
	return out
}

func routine(history []Message) bool {
	if len(history) == 0 || len(history) > 4 {
		return false
	}
	for _, m := range history {
		if m.Role != agy.RoleUser {
			continue
		}
		if len(m.Text) > 300 {
			return false
		}
		for _, word := range []string{"account", "password", "banned", "charge", "lost", "crash", "error", "bug", "already", "still", "failed", "doesn’t work", "doesn't work", "privacy", "report", "diagnos", "security", "abuse", "hacked", "refund", "payment", "child"} {
			if strings.Contains(strings.ToLower(m.Text), word) {
				return false
			}
		}
	}
	return true
}
