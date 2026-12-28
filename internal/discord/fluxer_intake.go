// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"errors"
)

// Only parse exact commands in the configured parent. Never quote a public
// message or the reporter's handle in a thread title.
func (d *fluxDesk) requests(ctx context.Context, active []fluxThread) error {
	var parent fluxThread
	if err := d.call(ctx, "GET", "/channels/"+d.parent, nil, &parent); err != nil {
		return err
	}
	if parent.ID != d.parent || parent.Guild != d.guild || parent.Type != 0 {
		return errors.New("ticket parent mismatch")
	}
	if !newer(parent.Last, d.state.ParentCursor) {
		return nil
	}
	msgs, err := d.messages(ctx, d.parent, d.state.ParentCursor)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if !snowID(m.ID) || !newer(m.ID, d.state.ParentCursor) {
			continue
		}
		if language, ok := ticketLanguage(m.Content, "!ticket", "en"); ok && human(m) && m.Edited == nil {
			if err = d.open(ctx, m, active, language); err != nil {
				return err
			}
		}
		d.state.ParentCursor = m.ID
		if err = d.save(); err != nil {
			return err
		}
	}
	return nil
}
func (d *fluxDesk) open(ctx context.Context, m fluxMessage, active []fluxThread, language string) error {
	// A deterministic name lets us recover after a lost creation receipt.
	name := "Bug " + m.ID
	var th fluxThread
	for _, c := range active {
		if !d.valid(c) {
			continue
		}
		if c.Owner == d.botID && c.Name == name {
			th = c
			break
		}
	}
	for id, t := range d.state.Tickets {
		if t.Reporter == m.Author.ID && !t.Closed && t.Step < len(t.Answers) {
			if t.Request != m.ID {
				return nil
			}
			if th.ID == "" {
				if err := d.call(ctx, "GET", "/channels/"+id, nil, &th); err != nil {
					return err
				}
			}
			break
		}
	}
	if th.ID == "" {
		if err := d.call(ctx, "POST", "/channels/"+d.parent+"/threads", map[string]any{"type": 12, "name": name, "invitable": false}, &th); err != nil {
			return err
		}
	}
	if !d.valid(th) || th.Owner != d.botID || th.Name != name {
		return errors.New("invalid private thread receipt")
	}
	t := d.state.Tickets[th.ID]
	if t == nil {
		t = &intake{Language: language, Reporter: m.Author.ID, Request: m.ID, Cursor: th.Last}
		d.state.Tickets[th.ID] = t
		if err := d.save(); err != nil {
			return err
		}
	}
	if t.Reporter != m.Author.ID || t.Request != m.ID {
		return errors.New("ticket requester mismatch")
	}
	if err := d.call(ctx, "PUT", "/channels/"+th.ID+"/thread-members/"+t.Reporter, nil, nil); err != nil {
		return err
	}
	return d.send(ctx, th.ID, "start", promptsFor(t.Language).questions[0])
}
