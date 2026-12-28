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
)

func TestFluxerTicketLanguages(t *testing.T) {
	for lang, prompts := range ticketLanguages {
		t.Run(lang, func(t *testing.T) {
			start := "!ticket " + lang
			if lang == "en" {
				start = "!ticket"
			}
			got, ok := ticketLanguage(strings.ToUpper(start), "!ticket", "en")
			if !ok || got != lang {
				t.Fatal(got)
			}
			var history []fluxMessage
			for i, q := range prompts.questions {
				if !strings.Contains(q, fmt.Sprintf("%d/5", i+1)) {
					t.Fatal(q)
				}
				m := deskMessage(fmt.Sprint(10+2*i), "88", q)
				m.Author.Bot = true
				history = append(history, m, deskMessage(fmt.Sprint(11+2*i), "20", "answer"))
			}
			history = append(history, deskMessage("20", "20", "!help"))
			done := deskMessage("21", "88", prompts.receipt)
			done.Author.Bot = true
			history = append(history, done)
			if refs, ok := prompts.recoverAnswers(history, "88", "20"); !ok || refs[4] != "19" {
				t.Fatal(refs)
			}
			history[0].Content = legacyFirst
			if _, ok := prompts.recoverAnswers(history, "88", "20"); ok != (lang == "en") {
				t.Fatal("incorrect legacy recovery")
			}
		})
	}
	if promptsFor("") != ticketLanguages["en"] {
		t.Fatal("missing legacy fallback")
	}
	for _, msg := range []string{"!tickets", "!ticket es more", "!ticket pt-BR", "!ticket xx", "!ticket es\nprivate details", ""} {
		if _, ok := ticketLanguage(msg, "!ticket", "en"); ok {
			t.Fatal(msg)
		}
	}
}

func TestFluxerTicketLanguageRetry(t *testing.T) {
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	var sent []string
	var messages []fluxMessage
	var invites, notices int
	failed := false
	edited := "edited"
	ignored := deskMessage("101", "20", "!ticket pt")
	ignored.Edited = &edited
	hook := deskMessage("102", "20", "!ticket pt")
	hook.Webhook = "12"
	bot := deskMessage("103", "20", "!ticket pt")
	bot.Author.Bot = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/40":
			fmt.Fprint(w, `{"id":"40","guild_id":"30","type":0,"last_message_id":"105"}`)
		case "GET /api/v1/channels/40/messages":
			enc.Encode([]fluxMessage{deskMessage("105", "20", "!ticket es"), deskMessage("104", "20", "!ticket en private details"), bot, hook, ignored})
		case "POST /api/v1/channels/40/threads":
			fmt.Fprint(w, `{"id":"10","name":"Bug 105","type":12,"owner_id":"88","parent_id":"40","guild_id":"30"}`)
		case "PUT /api/v1/channels/10/thread-members/20":
			invites++
			w.WriteHeader(204)
		case "GET /api/v1/channels/10/messages":
			enc.Encode(messages)
		case "POST /api/v1/channels/10/messages":
			var body struct{ Content string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if !failed && body.Content == ticketLanguages["pt"].questions[0] {
				failed = true
				w.WriteHeader(503)
				return
			}
			sent = append(sent, body.Content)
			fmt.Fprint(w, `{"id":"222","channel_id":"10"}`)
		case "POST /api/v1/channels/50/messages":
			notices++
			fmt.Fprint(w, `{"id":"333","channel_id":"50"}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	d := fluxDesk{origin: srv.URL, botID: "88", guild: "30", parent: "40", staff: "50", http: srv.Client(), doc: st.Doc("desk")}
	d.state.Tickets = map[string]*intake{}
	if err := d.requests(ctx, nil); err != nil {
		t.Fatal(err)
	}
	es, pt := ticketLanguages["es"], ticketLanguages["pt"]
	if invites != 1 || len(sent) != 1 || sent[0] != es.questions[0] {
		t.Fatal(invites, sent)
	}
	guide := func(id, author, text string) error {
		d.state = ticketState{}
		if err := d.doc.Load(&d.state); err != nil {
			t.Fatal(err)
		}
		messages = []fluxMessage{deskMessage(id, author, text)}
		return d.guide(ctx, fluxThread{ID: "10", Type: 12, Owner: "88", Parent: "40", Guild: "30", Last: id})
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(guide("106", "21", "!help"))
	must(guide("107", "20", "  !HELP "))
	must(guide("107", "20", "!help"))
	if len(sent) != 2 || sent[1] != es.help || d.state.Tickets["10"].Step != 0 {
		t.Fatal(sent)
	}
	sent = sent[:1]
	must(guide("108", "20", "!restart xx"))
	if len(sent) != 2 || !strings.Contains(sent[1], "!restart es") || d.state.Tickets["10"].Step != 0 {
		t.Fatal(sent)
	}
	sent = sent[:1]
	must(guide("110", "21", "!restart pt"))
	messages = []fluxMessage{deskMessage("112", "20", "!help"), deskMessage("111", "20", "Switch")}
	must(d.guide(ctx, fluxThread{ID: "10", Type: 12, Owner: "88", Parent: "40", Guild: "30", Last: "112"}))
	if len(sent) != 3 || sent[2] != es.help || d.state.Tickets["10"].Answers[0] != "111" {
		t.Fatal(sent)
	}
	sent = sent[:2]
	if sent[1] != es.questions[1] {
		t.Fatal(sent)
	}
	if guide("122", "20", "!restart pt") == nil || d.state.Tickets["10"].Language != "es" {
		t.Fatal("failed prompt switched languages")
	}
	must(guide("122", "20", "!restart pt"))
	must(guide("123", "20", "!restart"))
	if len(sent) != 4 || sent[2] != pt.questions[0] || sent[3] != pt.questions[0] {
		t.Fatal(sent)
	}
	for i := 0; i < 5; i++ {
		must(guide(fmt.Sprint(124+i), "20", "answer"))
	}
	if len(sent) != 9 || sent[8] != pt.receipt || d.state.Tickets["10"].Answers[0] != "124" {
		t.Fatal(sent)
	}
	for i := 1; i < 5; i++ {
		if sent[3+i] != pt.questions[i] {
			t.Fatal(i)
		}
	}

	must(guide("129", "20", "!help"))
	ticket := d.state.Tickets["10"]
	if len(sent) != 10 || sent[9] != pt.help || notices != 1 || ticket.Followup != "" || ticket.Answers[4] != "128" {
		t.Fatal("help affected submitted report", notices, sent)
	}
}
