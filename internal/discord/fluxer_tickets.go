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
	"pakka/internal/tickets"
)

type fluxThread struct {
	Name        string
	Tags        []struct{ ID, Name string } `json:"available_tags"`
	Recipients  []struct{ ID string }
	ID          string
	Type        int
	Guild       string `json:"guild_id"`
	Parent      string `json:"parent_id"`
	Owner       string `json:"owner_id"`
	Last        string `json:"last_message_id"`
	Permissions []struct {
		ID, Allow, Deny string
		Type            int
	} `json:"permission_overwrites"`
}
type fluxMessage struct {
	Reference *struct {
		Message string `json:"message_id"`
	} `json:"message_reference"`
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
	Reporter, Request string
	Language          string
	DM, DMOffset      string
	Prompts           map[string]bool
	Cursor            string
	Step              int
	Answers           [5]string
	Followup          string
	Assigned          string
	Forwarded         string
	Closed            bool
}
type ticketState struct {
	ParentCursor string
	Posts        map[string]*deskPost
	Forward      map[string]string
	Cursor       string
	Tickets      map[string]*intake
}
type fluxDesk struct {
	botID, forum                               string
	support                                    *fluxSupport
	nextSync                                   time.Time
	origin, token, guild, parent, staff, admin string
	http                                       *http.Client
	doc                                        store.Doc
	state                                      ticketState
	trigger                                    T3Trigger
	triage                                     *TriageMonitor
}

var errDeskMissing = errors.New("ticket resource missing")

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
	return d.request(ctx, method, path, "application/json", b, out)
}
func (d *fluxDesk) request(ctx context.Context, method, path, contentType string, b []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, d.origin+"/api/v1"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+d.token)
	req.Header.Set("Content-Type", contentType)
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
		if err := d.send(ctx, id, "start", ticketLanguages["en"].questions[0]); err != nil {
			return err
		}
		t = &intake{Cursor: th.Last, Reporter: th.Owner}
		d.state.Tickets[id] = t
		return d.save()
	}
	if !t.Closed && t.Step == len(t.Answers) && t.Answers[4] == "" && t.Reporter != "" {
		history, err := d.messages(ctx, id, "")
		if err != nil {
			return err
		}
		if answers, ok := promptsFor(t.Language).recoverAnswers(history, d.botID, t.Reporter); ok {
			t.Answers = answers
			d.nextSync = time.Time{}
			if err := d.save(); err != nil {
				return err
			}
		}
	}
	if t.Closed || th.Last == "" || !newer(th.Last, t.Cursor) {
		return nil
	}
	msgs, err := d.messages(ctx, id, t.Cursor)
	if err != nil {
		return err
	}
	// Multiple messages typed before the next question are one answer.
	reporter := t.Reporter
	if reporter == "" {
		reporter = th.Owner
	}
	lastAnswer := ""
	for _, m := range msgs {
		if human(m) && m.Author.ID == reporter && !ticketHelp(m.Content) {
			lastAnswer = m.ID
		}
	}
	for _, m := range msgs {
		if !snowID(m.ID) || !newer(m.ID, t.Cursor) {
			continue
		}
		if human(m) && m.Author.ID == reporter && m.Edited == nil && ticketHelp(m.Content) {
			if err = d.send(ctx, id, "help-"+m.ID, promptsFor(t.Language).help); err != nil {
				return err
			}
		} else if m.ID == lastAnswer {
			next := t.Step + 1
			prompts := promptsFor(t.Language)
			language, restart := ticketLanguage(m.Content, "!restart", t.Language)
			// A mistyped language choice must not become a bug report answer.
			if !restart && t.Step < len(t.Answers) && strings.EqualFold(strings.Fields(m.Content)[0], "!restart") {
				if err = d.send(ctx, id, m.ID, "`!restart en` · English / `!restart es` · Español / `!restart pt` · Português"); err != nil {
					return err
				}
				t.Cursor = m.ID
				if err = d.save(); err != nil {
					return err
				}
				continue
			}
			if restart && t.Step < len(t.Answers) {
				prompts = promptsFor(language)
				next = 0
			}
			switch {
			case next < len(t.Answers):
				if err = d.send(ctx, id, m.ID, prompts.questions[next]); err != nil {
					return err
				}
			case next == len(t.Answers):
				d.nextSync = time.Time{}
				if err = d.send(ctx, d.staff, m.ID, "New bug ticket <#"+id+"> · `"+id+"` · Review the private thread. Use `!tickets` for staff actions."); err != nil {
					return err
				}
				if err = d.send(ctx, id, m.ID, prompts.receipt); err != nil {
					return err
				}
			default:
				if err = d.send(ctx, d.staff, m.ID, "New player reply in <#"+id+">."); err != nil {
					return err
				}
				next = len(t.Answers)
			}
			switch {
			case next == 0:
				t.Language = language
				t.Answers = [5]string{}
				t.Followup = ""
			case t.Step < len(t.Answers):
				t.Answers[t.Step] = m.ID
			default:
				t.Followup = m.ID
				d.nextSync = time.Time{}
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
	return d.execute(ctx, m, d.staff, "")
}
func (d *fluxDesk) execute(ctx context.Context, m fluxMessage, dest, bound string) error {
	if !human(m) || m.Edited != nil || !strings.HasPrefix(m.Content, "!") {
		return nil
	}
	args := strings.Fields(m.Content)
	switch args[0] {
	case "!tickets", "!claim", "!reply", "!forward", "!close", "!show":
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
	ack := func(text string) error { return d.send(ctx, dest, m.ID, text) }
	if bound != "" && args[0] != "!tickets" {
		args = append([]string{args[0], bound}, args[1:]...)
	}
	if args[0] == "!tickets" {
		lines := []string{"**Bug tickets** · `!claim ID` · `!reply ID message` · `!forward ID reviewed summary` · `!close ID`"}
		if d.support != nil {
			text, e := d.support.List(ctx)
			if e != nil {
				text = "OpenPak support is unavailable. Try again shortly."
			}
			lines = append(lines, text)
		}
		lines = append(lines, "**Fluxer threads**")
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
			if t.Step >= len(t.Answers) {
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
			lines = append(lines, "No active Fluxer reports.")
		}
		return ack(strings.Join(lines, "\n"))
	}
	if len(args) >= 2 && strings.HasPrefix(args[1], "#") && snowID(args[1][1:]) {
		return d.supportCommand(ctx, args, m, ack)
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
	case "!show":
		return ack("Private report <#" + id + ">")
	case "!reply":
		if dest == d.forum {
			return errors.New("forum parent cannot receive replies")
		}
		if d.forum != "" && t.Reporter != "" && d.state.Posts[id] != nil {
			if err := d.direct(ctx, id, t, m.ID, body); err != nil {
				return ack("DM delivery unconfirmed. Check the private ticket before retrying.")
			}
			return ack("Pakka sent a private message to the reporter.")
		}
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
		if d.openStaffThread(ctx, r, m.Author.ID) != nil {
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
	if d.botID != "" {
		if err := d.requests(ctx, active.Threads); err != nil {
			problem = err
		}
	}

	for _, th := range active.Threads {
		if err := d.guide(ctx, th); err != nil {
			problem = err
		}
	}
	if d.forum != "" {
		if err := d.forumPoll(ctx, active.Threads); err != nil {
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
func StartFluxerTickets(ctx context.Context, st *store.Store, trigger T3Trigger, log *slog.Logger, client *tickets.Client, bridge *TicketBridge) {
	env := os.Getenv
	if env("PAKKA_FLUXER_BUGS") == "" {
		// Keep presence independent of staff intake. The ticket configuration
		// below already owns a connection when that integration is enabled.
		if env("PAKKA_FLUXER_ORIGIN") == "https://community.openpak.org" && snowID(env("PAKKA_FLUXER_BOT_ID")) && env("PAKKA_FLUXER_BOT_TOKEN") != "" {
			d := &fluxDesk{token: env("PAKKA_FLUXER_BOT_TOKEN")}
			go d.gateway(ctx, nil, log)
		}
		return
	}
	d := &fluxDesk{origin: env("PAKKA_FLUXER_ORIGIN"), token: env("PAKKA_FLUXER_BOT_TOKEN"), guild: env("PAKKA_FLUXER_GUILD"), parent: env("PAKKA_FLUXER_BUGS"), staff: env("PAKKA_FLUXER_TICKETS"), admin: env("PAKKA_FLUXER_ADMIN_ROLE"), trigger: trigger, http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if st == nil || d.origin != "https://community.openpak.org" || d.token == "" || !snowID(d.guild) || !snowID(d.parent) || !snowID(d.staff) || !snowID(d.admin) || d.admin == d.guild || d.staff == d.parent {
		log.Error("invalid Fluxer ticket configuration")
		return
	}
	d.botID = env("PAKKA_FLUXER_BOT_ID")
	d.forum = env("PAKKA_FLUXER_FORUM")
	if !snowID(d.botID) || !snowID(d.forum) {
		log.Error("missing Fluxer bot or forum identifier")
		return
	}
	if bridge != nil {
		d.triage = bridge.triage
	}
	d.support = newFluxSupport(client)
	if d.support != nil {
		d.support.bridge = bridge
	}
	wake := make(chan struct{}, 1)
	go d.gateway(ctx, wake, log)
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
			case <-wake:
			}
		}
	}()
}
