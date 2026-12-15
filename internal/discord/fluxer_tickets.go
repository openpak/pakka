// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"pakka/internal/store"
)

type fluxThread struct {
	ID          string
	Type        int
	Guild       string                      `json:"guild_id"`
	Parent      string                      `json:"parent_id"`
	Owner       string                      `json:"owner_id"`
	Last        string                      `json:"last_message_id"`
	Permissions []struct{ ID, Deny string } `json:"permission_overwrites"`
}
type fluxMessage struct {
	ID, Content string
	Type        int
	Webhook     string  `json:"webhook_id"`
	Edited      *string `json:"edited_timestamp"`
	Author      struct {
		ID  string
		Bot bool
	}
}
type intake struct {
	Cursor    string
	Step      int
	Assigned  string
	Forwarded string
	Closed    bool
}
type ticketState struct {
	Cursor  string
	Tickets map[string]*intake
}
type fluxDesk struct {
	origin, token, guild, parent, staff, admin string
	http                                       *http.Client
	doc                                        store.Doc
	state                                      ticketState
	trigger                                    T3Trigger
}

var errDeskMissing = errors.New("ticket resource missing")

var questions = []string{
	"1/5 · Which console or platform? Reply with Switch, Wii U, 3DS, Wii, DS, PlayStation, Xbox, PC or another platform. Keep private details and keys out of this ticket.",
	"2/5 · Which game? Include the title and game version, or say “not game-specific”.",
	"3/5 · Are you playing on hardware or an emulator? For an emulator, include its name, build and operating system.",
	"4/5 · Which firmware and OpenPak patcher versions are installed? Say “unknown” if unsure.",
	"5/5 · What happened? Include steps to reproduce, what you expected and any error code. You can attach a redacted screenshot with your message.",
}

func snowID(id string) bool {
	n, e := strconv.ParseUint(id, 10, 64)
	return e == nil && n > 0 && strconv.FormatUint(n, 10) == id
}
func (d *fluxDesk) call(ctx context.Context, method, path string, body, out any) error {
	var b []byte
	if body != nil {
		var err error
		b, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, d.origin+"/api/v1"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+d.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Fluxer-Features", "channel_threads")
	resp, err := d.http.Do(req)
	if err != nil {
		return errors.New("ticket transport unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return errDeskMissing
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ticket API status %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out) != nil {
		return errors.New("invalid ticket API response")
	}
	return nil
}
func (d *fluxDesk) send(ctx context.Context, ch, key, text string) error {
	digest := sha256.Sum256([]byte(ch + "/" + key))
	var r struct {
		ID      string
		Channel string `json:"channel_id"`
	}
	err := d.call(ctx, "POST", "/channels/"+ch+"/messages", map[string]any{"content": text, "nonce": fmt.Sprintf("%x", digest[:12]), "allowed_mentions": map[string]any{"parse": []string{}}}, &r)
	if err != nil {
		return err
	}
	if !snowID(r.ID) || r.Channel != ch {
		return errors.New("invalid message receipt")
	}
	return nil
}
func (d *fluxDesk) messages(ctx context.Context, ch, cursor string) ([]fluxMessage, error) {
	var msgs []fluxMessage
	path := "/channels/" + ch + "/messages?limit=100"
	if cursor != "" {
		path += "&after=" + cursor
	}
	if err := d.call(ctx, "GET", path, nil, &msgs); err != nil {
		return nil, err
	}
	sort.Slice(msgs, func(i, j int) bool { return newer(msgs[j].ID, msgs[i].ID) })
	return msgs, nil
}
func newer(a, b string) bool { return len(a) > len(b) || len(a) == len(b) && a > b }
func human(m fluxMessage) bool {
	return snowID(m.ID) && snowID(m.Author.ID) && !m.Author.Bot && m.Webhook == "" && (m.Type == 0 || m.Type == 19) && strings.TrimSpace(m.Content) != ""
}
func (d *fluxDesk) save() error { return d.doc.Save(&d.state) }
func (d *fluxDesk) valid(th fluxThread) bool {
	return th.Type == 12 && th.Guild == d.guild && th.Parent == d.parent && snowID(th.Owner) && snowID(th.ID)
}
func (d *fluxDesk) guide(ctx context.Context, th fluxThread) error {
	if !d.valid(th) {
		return nil
	}
	id := th.ID
	t := d.state.Tickets[id]
	if t == nil {
		// The initial description precedes the questions. Never treat it as a console.
		if err := d.send(ctx, id, "start", questions[0]); err != nil {
			return err
		}
		t = &intake{Cursor: th.Last}
		d.state.Tickets[id] = t
		return d.save()
	}
	if t.Closed || th.Last == "" || !newer(th.Last, t.Cursor) {
		return nil
	}
	msgs, err := d.messages(ctx, id, t.Cursor)
	if err != nil {
		return err
	}
	// Multiple messages typed before the next question are one answer.
	lastAnswer := ""
	for _, m := range msgs {
		if human(m) && m.Author.ID == th.Owner {
			lastAnswer = m.ID
		}
	}
	for _, m := range msgs {
		if !snowID(m.ID) || !newer(m.ID, t.Cursor) {
			continue
		}
		if m.ID == lastAnswer {
			next := t.Step + 1
			if strings.EqualFold(strings.TrimSpace(m.Content), "!restart") && t.Step < len(questions) {
				next = 0
			}
			switch {
			case next < len(questions):
				if err = d.send(ctx, id, m.ID, questions[next]); err != nil {
					return err
				}
			case next == len(questions):
				if err = d.send(ctx, d.staff, m.ID, "New bug ticket <#"+id+"> · `"+id+"` · Review the private thread. Use `!tickets` for staff actions."); err != nil {
					return err
				}
				if err = d.send(ctx, id, m.ID, "Thanks. Your ticket is with staff. You can add details in this thread."); err != nil {
					return err
				}
			default:
				if err = d.send(ctx, d.staff, m.ID, "New player reply in <#"+id+">."); err != nil {
					return err
				}
				next = len(questions)
			}
			t.Step = next
		}
		t.Cursor = m.ID
		if err = d.save(); err != nil {
			return err
		}
	}
	return nil
}
func (d *fluxDesk) authorized(ctx context.Context, id string) (bool, error) {
	var member struct{ Roles []string }
	if err := d.call(ctx, "GET", "/guilds/"+d.guild+"/members/"+id, nil, &member); err != nil {
		return false, err
	}
	for _, r := range member.Roles {
		if r == d.admin {
			return true, nil
		}
	}
	return false, nil
}
func (d *fluxDesk) command(ctx context.Context, m fluxMessage) error {
	if !human(m) || m.Edited != nil || !strings.HasPrefix(m.Content, "!") {
		return nil
	}
	args := strings.Fields(m.Content)
	switch args[0] {
	case "!tickets", "!claim", "!reply", "!forward", "!close":
	default:
		return nil
	}
	ok, err := d.authorized(ctx, m.Author.ID)
	if errors.Is(err, errDeskMissing) {
		return nil
	}
	if err != nil || !ok {
		return err
	}
	ack := func(text string) error { return d.send(ctx, d.staff, m.ID, text) }
	if args[0] == "!tickets" {
		lines := []string{"**Bug tickets** · `!claim ID` · `!reply ID message` · `!forward ID reviewed summary` · `!close ID`"}
		var ids []string
		for id, t := range d.state.Tickets {
			if !t.Closed {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			t := d.state.Tickets[id]
			status := "collecting details"
			if t.Step >= len(questions) {
				status = "ready"
			}
			if t.Assigned != "" {
				status += " · claimed"
			}
			if t.Forwarded != "" {
				status += " · " + t.Forwarded
			}
			if len(strings.Join(lines, "\n")) > 1750 {
				lines = append(lines, "More tickets in #bugs.")
				break
			}
			lines = append(lines, "<#"+id+"> · `"+id+"` · "+status)
		}
		if len(ids) == 0 {
			lines = append(lines, "No open tickets.")
		}
		return ack(strings.Join(lines, "\n"))
	}
	if len(args) < 2 || !snowID(args[1]) {
		return ack("Use a ticket ID from `!tickets`.")
	}
	id := args[1]
	t := d.state.Tickets[id]
	if t == nil || t.Closed {
		return ack("Ticket unavailable or closed.")
	}
	var th fluxThread
	if err = d.call(ctx, "GET", "/channels/"+id, nil, &th); errors.Is(err, errDeskMissing) {
		t.Closed = true
		return ack("Ticket no longer available.")
	} else if err != nil {
		return err
	}
	if !d.valid(th) || th.ID != id {
		return ack("Ticket is outside the private bug queue.")
	}
	body := strings.Join(args[2:], " ")
	if (args[0] == "!reply" || args[0] == "!forward") && (body == "" || len(body) > 1600) {
		return ack("Include a short message after the ID.")
	}
	switch args[0] {
	case "!claim":
		if t.Assigned != "" && t.Assigned != m.Author.ID {
			return ack("Already claimed by another admin.")
		}
		t.Assigned = m.Author.ID
		return ack("Claimed <#" + id + ">.")
	case "!reply":
		if err = d.send(ctx, id, m.ID, body); err != nil {
			return err
		}
		return ack("Pakka replied in <#" + id + ">.")
	case "!close":
		if err = d.call(ctx, "PATCH", "/channels/"+id, map[string]bool{"locked": true, "archived": true}, nil); err != nil {
			return err
		}
		t.Closed = true
		return ack("Closed ticket " + id + ".")
	case "!forward":
		if t.Forwarded != "" {
			return ack("Handoff already recorded as " + t.Forwarded + ". Check T3 before retrying.")
		}
		if d.trigger == nil {
			return ack("T3 is unavailable. No data sent.")
		}
		// Persist the attempt first. An ambiguous timeout must not open a second agent.
		t.Forwarded = "unconfirmed"
		if err = d.save(); err != nil {
			return err
		}
		r := TriageBugReport{ID: "fluxer-" + id, Source: "fluxer", TicketCategory: "bug", TicketSubject: "Fluxer bug report", StaffSummary: body, CreatedAt: time.Now()}
		if d.trigger.OpenThread(ctx, r, m.Author.ID) != nil {
			return ack("Handoff unconfirmed. Check T3 before taking further action.")
		}
		t.Forwarded = "sent"
		if err = d.save(); err != nil {
			return err
		}
		return ack("Sent the reviewed summary for <#" + id + "> to T3.")
	}
	return nil
}

func (d *fluxDesk) poll(ctx context.Context) error {
	var staff fluxThread
	if err := d.call(ctx, "GET", "/channels/"+d.staff, nil, &staff); err != nil {
		return err
	}
	private := false
	for _, p := range staff.Permissions {
		n, _ := strconv.ParseUint(p.Deny, 10, 64)
		if p.ID == d.guild && n&1024 != 0 {
			private = true
		}
	}
	if !private || staff.Guild != d.guild || staff.ID != d.staff || staff.Type != 0 {
		return errors.New("ticket queue permissions refused")
	}
	if d.state.Tickets == nil {
		d.state = ticketState{Cursor: staff.Last, Tickets: map[string]*intake{}}
		if err := d.save(); err != nil {
			return err
		}
	}
	var active struct{ Threads []fluxThread }
	if err := d.call(ctx, "GET", "/guilds/"+d.guild+"/threads/active", nil, &active); err != nil {
		return err
	}
	var problem error
	for _, th := range active.Threads {
		if err := d.guide(ctx, th); err != nil {
			problem = err
		}
	}
	if newer(staff.Last, d.state.Cursor) {
		msgs, err := d.messages(ctx, d.staff, d.state.Cursor)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if !snowID(m.ID) || !newer(m.ID, d.state.Cursor) {
				continue
			}
			if err := d.command(ctx, m); err != nil {
				return err
			}
			d.state.Cursor = m.ID
			if err := d.save(); err != nil {
				return err
			}
		}
	}
	return problem
}

// StartFluxerTickets serves one explicitly configured guild and private staff queue.
func StartFluxerTickets(ctx context.Context, st *store.Store, trigger T3Trigger, log *slog.Logger) {
	env := os.Getenv
	if env("PAKKA_FLUXER_BUGS") == "" {
		return
	}
	d := &fluxDesk{origin: env("PAKKA_FLUXER_ORIGIN"), token: env("PAKKA_FLUXER_BOT_TOKEN"), guild: env("PAKKA_FLUXER_GUILD"), parent: env("PAKKA_FLUXER_BUGS"), staff: env("PAKKA_FLUXER_TICKETS"), admin: env("PAKKA_FLUXER_ADMIN_ROLE"), trigger: trigger, http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if st == nil || d.origin != "https://community.openpak.org" || d.token == "" || !snowID(d.guild) || !snowID(d.parent) || !snowID(d.staff) || !snowID(d.admin) || d.admin == d.guild || d.staff == d.parent {
		log.Error("invalid Fluxer ticket configuration")
		return
	}
	d.doc = st.Doc("fluxer-tickets-" + d.guild + "-" + d.parent + "-" + d.staff)
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			d.state = ticketState{}
			if err := d.doc.Load(&d.state); err != nil {
				log.Warn("Fluxer ticket state unavailable")
			} else if err := d.poll(ctx); err != nil {
				log.Warn("Fluxer ticket check incomplete", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
