// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type deskPost struct{ ID, Cursor, Status, Revision string }
type forumItem struct{ title, detail, status, source, revision string }

func (d *fluxDesk) supportCommand(ctx context.Context, args []string, m fluxMessage, ack func(string) error) error {
	if d.support == nil {
		return ack("OpenPak support is unavailable.")
	}
	id := args[1]
	body := strings.Join(args[2:], " ")
	d.nextSync = time.Time{}
	if args[0] != "!forward" {
		text, err := d.support.Action(ctx, args[0], id, body, m.Author.ID)
		if err != nil {
			return ack("OpenPak support could not confirm this action. Check before retrying.")
		}
		return ack(text)
	}
	if body == "" || len(body) > 1600 {
		return ack("Include a reviewed summary without player details.")
	}
	if d.trigger == nil {
		return ack("T3 is unavailable.")
	}
	if ok, err := d.support.CheckOpen(ctx, id); err != nil || !ok {
		return ack("Could not verify an active ticket.")
	}
	if d.state.Forward == nil {
		d.state.Forward = map[string]string{}
	}
	if d.state.Forward[id] != "" {
		return ack("Handoff already " + d.state.Forward[id] + ". Check T3.")
	}
	d.state.Forward[id] = "unconfirmed"
	if err := d.save(); err != nil {
		return err
	}
	n, _ := strconv.ParseInt(id[1:], 10, 64)
	r := TriageBugReport{ID: "support-" + id[1:], Source: "ticket", TicketID: n, TicketSubject: "OpenPak support", StaffSummary: body, CreatedAt: time.Now()}
	if d.trigger.OpenThread(ctx, r, m.Author.ID) != nil {
		return ack("Handoff unconfirmed. Check T3.")
	}
	d.state.Forward[id] = "sent"
	if err := d.save(); err != nil {
		return err
	}
	return ack("Sent the reviewed summary to T3.")
}

func (d *fluxDesk) inventory(ctx context.Context) (map[string]forumItem, error) {
	items := map[string]forumItem{}
	for id, t := range d.state.Tickets {
		if t.Step < len(questions) && !t.Closed {
			continue
		}
		status := "Open"
		if t.Assigned != "" {
			status = "Claimed"
		}
		if t.Forwarded == "sent" {
			status = "Forwarded"
		}
		if t.Closed {
			status = "Closed"
		}
		items[id] = forumItem{"Bug " + id, "Review the private conversation in <#" + id + ">.", status, "Fluxer", t.Answers[4] + "-" + t.Followup}
	}
	if d.support == nil {
		return nil, errSupportQueue
	}
	for _, state := range []string{"open", "waiting"} {
		rows, err := d.support.client.List(ctx, state)
		if err != nil {
			return nil, errSupportQueue
		}
		for _, row := range rows {
			if row.ID <= 0 || row.Status != state {
				continue
			}
			key := fmt.Sprintf("#%d", row.ID)
			status := "Open"
			if state == "waiting" {
				status = "Waiting"
			}
			if row.Assignee != "" && state == "open" {
				status = "Claimed"
			}
			if d.state.Forward[key] == "sent" {
				status = "Forwarded"
			}
			label := supportSummary(row)
			category := label[strings.LastIndex(label, " · ")+len(" · "):]
			items[key] = forumItem{"Ticket " + key + " · " + category, "OpenPak support " + key + " · " + category, status, "OpenPak", fmt.Sprintf("v1-%d-%d", row.UpdatedAt.UnixNano(), row.Messages)}
		}
	}
	return items, nil
}

func (d *fluxDesk) forumPoll(ctx context.Context, active []fluxThread) error {
	var parent fluxThread
	if err := d.call(ctx, "GET", "/channels/"+d.forum, nil, &parent); err != nil {
		return err
	}
	if parent.ID != d.forum || parent.Guild != d.guild || parent.Type != 15 {
		return errors.New("ticket forum mismatch")
	}
	restricted := false
	for _, o := range parent.Permissions {
		allow, _ := strconv.ParseUint(o.Allow, 10, 64)
		if allow&1024 != 0 && o.ID != d.admin && o.ID != d.botID {
			return errors.New("ticket forum audience widened")
		}
		if o.ID == d.guild {
			deny, _ := strconv.ParseUint(o.Deny, 10, 64)
			restricted = deny&1024 != 0
		}
	}
	if !restricted {
		return errors.New("ticket forum is public")
	}
	tags := map[string]string{}
	for _, t := range parent.Tags {
		tags[t.Name] = t.ID
	}
	if d.state.Posts == nil {
		d.state.Posts = map[string]*deskPost{}
	}
	current := map[string]fluxThread{}
	for _, th := range active {
		if th.Guild == d.guild && th.Parent == d.forum && th.Type == 11 && th.Owner == d.botID {
			current[th.ID] = th
		}
	}
	for key, post := range d.state.Posts {
		th, ok := current[post.ID]
		if !ok || post.Status == "Closed" {
			continue
		}
		if newer(th.Last, post.Cursor) {
			msgs, err := d.messages(ctx, post.ID, post.Cursor)
			if err != nil {
				return err
			}
			for _, m := range msgs {
				if !snowID(m.ID) || !newer(m.ID, post.Cursor) {
					continue
				}
				// Commands that send player messages must not repeat after a failed receipt.
				post.Cursor = m.ID
				if err = d.save(); err != nil {
					return err
				}
				if err = d.execute(ctx, m, post.ID, key); err != nil {
					return err
				}
				if human(m) {
					d.nextSync = time.Time{}
				}
			}
		}
		if t := d.state.Tickets[key]; t != nil && t.DM != "" && !t.Closed {
			if err := d.directReplies(ctx, key, t, post.ID); err != nil {
				return err
			}
		}
	}
	if time.Now().Before(d.nextSync) {
		return nil
	}
	items, err := d.inventory(ctx)
	if err != nil {
		return err
	}
	for k, p := range d.state.Posts {
		if _, ok := items[k]; ok || p.Status == "Closed" || !strings.HasPrefix(k, "#") {
			continue
		}
		// Never infer closure from a truncated list or failed lookup.
		if row, e := d.support.get(ctx, k); e == nil && row.Status == "closed" {
			items[k] = forumItem{status: "Closed", source: "OpenPak"}
		}
	}
	var ids []string
	for k := range items {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	for _, key := range ids {
		item := items[key]
		post := d.state.Posts[key]
		if post != nil && post.Status == item.status && post.Revision == item.revision {
			continue
		}
		if !snowID(tags[item.status]) || !snowID(tags[item.source]) {
			return errors.New("ticket forum tags missing")
		}
		applied := []string{tags[item.status], tags[item.source]}
		if err := d.fillCard(ctx, key, &item); err != nil {
			return err
		}
		if post == nil {
			if item.status == "Closed" {
				continue
			}
			var th fluxThread
			for _, v := range current {
				if v.Name == item.title {
					th = v
					break
				}
			}
			if th.ID == "" {
				detail := item.detail + forumHelp
				payload := map[string]any{"name": item.title, "applied_tags": applied, "message": map[string]any{"content": detail, "allowed_mentions": map[string]any{"parse": []string{}}}}
				if err := d.call(ctx, "POST", "/channels/"+d.forum+"/threads", payload, &th); err != nil {
					return err
				}
			}
			if th.Guild != d.guild || th.Parent != d.forum || th.Owner != d.botID || th.Type != 11 || !snowID(th.ID) {
				return errors.New("forum receipt mismatch")
			}
			d.state.Posts[key] = &deskPost{ID: th.ID, Cursor: th.Last, Status: item.status, Revision: item.revision}
		} else {
			patch := map[string]any{"applied_tags": applied}
			if item.status != "Closed" {
				// Only update our own starter in the same restricted forum.
				th, ok := current[post.ID]
				if !ok {
					continue
				}
				if th.Name != item.title {
					patch["name"] = item.title
				}
				body := map[string]any{"content": item.detail + forumHelp, "allowed_mentions": map[string]any{"parse": []string{}}}
				if err := d.call(ctx, "PATCH", "/channels/"+post.ID+"/messages/"+post.ID, body, nil); err != nil {
					return err
				}
			}
			if item.status == "Closed" {
				patch["archived"] = true
				patch["locked"] = true
			}
			if err := d.call(ctx, "PATCH", "/channels/"+post.ID, patch, nil); err != nil {
				return err
			}
			post.Status = item.status
			post.Revision = item.revision
		}
		// Spread backfill across polls to respect channel creation rate limits.
		return d.save()
	}
	d.nextSync = time.Now().Add(time.Minute)
	return nil
}
