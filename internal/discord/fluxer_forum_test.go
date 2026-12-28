// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pakka/internal/store"
	"pakka/internal/tickets"
)

func TestFluxerForumBackfillAndDM(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	support := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/tickets/11" {
			fmt.Fprint(w, `{"ticket":{"id":11,"category":"switch","status":"waiting","subject":"Hub error"},"messages":[{"ticket_id":11,"body":"Game fails to connect"},{"ticket_id":11,"body":"SECRET","internal":true}]}`)
		} else if r.URL.Query().Get("status") == "waiting" {
			fmt.Fprint(w, `{"tickets":[{"id":11,"category":"switch","status":"waiting","subject":"SECRET"}]}`)
		} else {
			fmt.Fprint(w, `{"tickets":[]}`)
		}
	})
	var starts, posts, invites int
	var responses []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")
		switch path {
		case "/channels/40/threads":
			starts++
			fmt.Fprint(w, `{"id":"100","name":"Bug 123","type":12,"owner_id":"88","parent_id":"40","guild_id":"30"}`)
		case "/channels/100/thread-members/20":
			invites++
			w.WriteHeader(204)
		case "/channels/100/messages":
			fmt.Fprint(w, `{"id":"222","channel_id":"100"}`)
		case "/channels/90":
			fmt.Fprint(w, `{"id":"90","guild_id":"30","type":15,"permission_overwrites":[{"id":"30","deny":"1024"}],"available_tags":[{"name":"Waiting","id":"5"},{"name":"OpenPak","id":"6"}]}`)
		case "/channels/90/threads":
			posts++
			var payload struct {
				Name    string
				Message struct{ Content string }
				Tags    []string `json:"applied_tags"`
			}
			json.NewDecoder(r.Body).Decode(&payload)
			if strings.Contains(payload.Name+payload.Message.Content, "SECRET") || !strings.Contains(payload.Name, "#11 · Hub error") || !strings.HasPrefix(payload.Message.Content, "Game fails to connect") || strings.Join(payload.Tags, ",") != "5,6" {
				t.Error("wrong backfill")
			}
			fmt.Fprint(w, `{"id":"77","type":11,"guild_id":"30","parent_id":"90","owner_id":"88","last_message_id":"77"}`)
		case "/users/@me/channels":
			fmt.Fprint(w, `{"id":"55","type":1,"recipients":[{"id":"20"}]}`)
		case "/channels/55/messages":
			if r.Method == "POST" {
				fmt.Fprint(w, `{"id":"600","channel_id":"55"}`)
				return
			}
			fmt.Fprint(w, `[{"id":"604","author":{"id":"20"},"content":"unrelated"},{"id":"603","author":{"id":"21"},"content":"wrong player","message_reference":{"message_id":"600"}},{"id":"602","author":{"id":"20"},"type":19,"content":"shared answer","message_reference":{"message_id":"600"}},{"id":"601","author":{"id":"20"},"content":"wrong ticket","message_reference":{"message_id":"599"}}]`)
		case "/channels/99/messages":
			var body struct{ Content string }
			json.NewDecoder(r.Body).Decode(&body)
			responses = append(responses, body.Content)
			fmt.Fprint(w, `{"id":"800","channel_id":"99"}`)
		default:
			t.Errorf("unexpected path %s", path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	d := fluxDesk{origin: srv.URL, token: "synthetic", guild: "30", parent: "40", forum: "90", botID: "88", http: srv.Client(), doc: st.Doc("desk"), support: support}
	d.state.Tickets = map[string]*intake{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.open(ctx, deskMessage("123", "20", "!ticket"), nil, "en"))
	must(d.open(ctx, deskMessage("124", "20", "!ticket"), nil, "en"))
	if starts != 1 || invites != 1 {
		t.Fatal("duplicate intake")
	}
	must(d.forumPoll(ctx, nil))
	must(d.forumPoll(ctx, nil))
	if posts != 1 || d.state.Posts["#11"].ID != "77" {
		t.Fatal("backfill not idempotent")
	}
	rec := d.state.Tickets["100"]
	must(d.direct(ctx, "100", rec, "1234", "hello"))
	must(d.directReplies(ctx, "100", rec, "99"))
	must(d.directReplies(ctx, "100", rec, "99"))
	if len(responses) != 1 || responses[0] != "**Player reply**\n> shared answer" {
		t.Fatal("DM isolation failure")
	}
}

func TestFluxerTicketCard(t *testing.T) {
	var r tickets.TicketResult
	r.Ticket = tickets.Ticket{ID: 9, Subject: "Unable to connect · player@example.org", AccountID: "SECRET"}
	r.Messages = []*tickets.Message{
		{TicketID: 9, Body: "Hub fails @everyone SW-1234-5678-9012 10.1.1.2", AttachmentName: "SECRET"},
		{TicketID: 9, Body: "Retry worked password=SECRET"},
		{TicketID: 9, Body: "Fixed https://secret.example.org/?token=SECRET", Staff: true},
		{TicketID: 9, Body: "SECRET", Internal: true},
		{TicketID: 5, Body: "SECRET"}}
	title, card := describeSupport(r, "switch")
	for _, v := range []string{"SECRET", "@everyone", "10.1.1.2", "player@example.org", "1234-5678", "https://"} {
		if strings.Contains(title+card, v) {
			t.Fatal("sensitive content exposed")
		}
	}
	for _, v := range []string{"#9 · Unable to connect", "Hub fails", "Attachment on file", "Retry worked", "Latest reply · Pakka", "Fixed", "3 messages"} {
		if !strings.Contains(title+card, v) {
			t.Errorf("missing %q", v)
		}
	}
}

func TestFluxerIntakeCardBoundToReporter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/channels/100")
		if path == "" {
			fmt.Fprint(w, `{"id":"100","type":12,"parent_id":"40","guild_id":"30","owner_id":"88"}`)
			return
		}
		id := strings.TrimPrefix(path, "/messages/")
		if id == "13" {
			http.NotFound(w, r)
			return
		}
		author := "20"
		if id == "12" {
			author = "21"
		}
		fmt.Fprintf(w, `{"id":"%s","author":{"id":"%s"},"content":"%s"}`, id, author, map[string]string{"10": "Switch", "11": "Race", "12": "private note", "14": "Disconnect @everyone https://example.org", "15": "Still broken"}[id])
	}))
	defer srv.Close()
	d := fluxDesk{origin: srv.URL, token: "synthetic", guild: "30", parent: "40", botID: "88", http: srv.Client()}
	d.state.Tickets = map[string]*intake{"100": {Reporter: "20", Answers: [5]string{"10", "11", "12", "13", "14"}, Followup: "15"}}
	item := forumItem{title: "Bug 100", detail: "<#100>", source: "Fluxer"}
	if err := d.fillCard(context.Background(), "100", &item); err != nil {
		t.Fatal(err)
	}
	if item.title != "Bug 100 · Race" || !strings.HasPrefix(item.detail, "Disconnect") {
		t.Fatal(item)
	}
	for _, part := range []string{"Switch", "Race", "Still broken", "<#100>"} {
		if !strings.Contains(item.detail, part) {
			t.Fatal(item)
		}
	}
	for _, part := range []string{"private note", "@everyone", "example.org"} {
		if strings.Contains(item.detail, part) {
			t.Fatal(item)
		}
	}
}

func TestFluxerRecoverAnswers(t *testing.T) {
	var history []fluxMessage
	for i, q := range ticketLanguages["en"].questions {
		prompt := fluxMessage{Content: q}
		prompt.Author.ID = "88"
		prompt.Author.Bot = true
		answer := fluxMessage{ID: fmt.Sprint(i + 10), Content: "answer"}
		answer.Author.ID = "20"
		history = append(history, prompt, answer)
	}
	done := history[0]
	done.Content = "Thanks. Your ticket is with staff. You can add details in this thread."
	history = append(history, done)
	if refs, ok := ticketLanguages["en"].recoverAnswers(history, "88", "20"); !ok || refs[4] != "14" {
		t.Fatal(refs)
	}
	history[3].Author.ID = "21"
	if _, ok := ticketLanguages["en"].recoverAnswers(history, "88", "20"); ok {
		t.Fatal("mixed reporters")
	}
}
