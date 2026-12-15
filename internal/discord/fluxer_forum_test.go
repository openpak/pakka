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

func TestFluxerForumBackfillAndDM(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	support := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") == "waiting" {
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
			if strings.Contains(payload.Name+payload.Message.Content, "SECRET") || !strings.Contains(payload.Name, "#11") || strings.Join(payload.Tags, ",") != "5,6" {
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
	must(d.open(ctx, deskMessage("123", "20", "!ticket"), nil))
	must(d.open(ctx, deskMessage("124", "20", "!ticket"), nil))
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
