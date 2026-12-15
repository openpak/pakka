// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
)

func (d *fluxDesk) direct(ctx context.Context, id string, t *intake, key, body string) error {
	var c fluxThread
	if err := d.call(ctx, "POST", "/users/@me/channels", map[string]string{"recipient_id": t.Reporter}, &c); err != nil {
		return err
	}
	if c.Type != 1 || !snowID(c.ID) || len(c.Recipients) != 1 || c.Recipients[0].ID != t.Reporter || c.Guild != "" {
		return errors.New("private recipient mismatch")
	}
	if t.DM != "" && t.DM != c.ID {
		return errors.New("private channel changed")
	}
	if t.DM == "" {
		t.DM = c.ID
		t.DMOffset = c.Last
		t.Prompts = map[string]bool{}
	}
	text := "**OpenPak support · " + id + "**\n" + body + "\n\nUse Reply on this message to share your answer with the admin ticket. Do not send passwords, keys or personal details."
	digest := sha256.Sum256([]byte("dm/" + key))
	var r struct {
		ID      string
		Channel string `json:"channel_id"`
	}
	if err := d.call(ctx, "POST", "/channels/"+c.ID+"/messages", map[string]any{"content": text, "nonce": fmt.Sprintf("%x", digest[:12]), "allowed_mentions": map[string]any{"parse": []string{}}}, &r); err != nil {
		return err
	}
	if !snowID(r.ID) || r.Channel != c.ID {
		return errors.New("missing private receipt")
	}
	t.Prompts[r.ID] = true
	if t.DMOffset == "" {
		t.DMOffset = r.ID
	}
	return d.save()
}

// Never forward unaddressed DMs, other tickets, or messages from a different account.
func (d *fluxDesk) directReplies(ctx context.Context, id string, t *intake, post string) error {
	msgs, err := d.messages(ctx, t.DM, t.DMOffset)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if !snowID(m.ID) || !newer(m.ID, t.DMOffset) {
			continue
		}
		if human(m) && m.Author.ID == t.Reporter && m.Reference != nil && t.Prompts[m.Reference.Message] {
			text := strings.ReplaceAll(m.Content, "\n", "\n> ")
			for i := 0; len(text) > 0; i++ {
				chars := []rune(text)
				n := min(len(chars), 850)
				if err = d.send(ctx, post, fmt.Sprintf("player/%s/%s/%d", id, m.ID, i), "**Player reply**\n> "+string(chars[:n])); err != nil {
					return err
				}
				text = string(chars[n:])
			}
		}
		t.DMOffset = m.ID
		if err = d.save(); err != nil {
			return err
		}
	}
	return nil
}
