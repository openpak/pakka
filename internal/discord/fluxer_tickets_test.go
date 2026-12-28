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

type deskTrigger struct {
	calls  int
	report TriageBugReport
	actor  string
	fail   bool
}

func (t *deskTrigger) OpenThread(_ context.Context, r TriageBugReport, a string) error {
	t.calls++
	t.report = r
	t.actor = a
	if t.fail {
		return fmt.Errorf("timeout")
	}
	return nil
}
func deskMessage(id, author, text string) fluxMessage {
	m := fluxMessage{ID: id, Content: text}
	m.Author.ID = author
	return m
}
func TestFluxerDesk(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("ambiguous=", fail), func(t *testing.T) {
			ctx := context.Background()
			st, err := store.OpenFiles(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			trigger := &deskTrigger{fail: fail}
			var sent []string
			var closed bool
			var staff, player []fluxMessage
			active := fluxThread{ID: "10", Type: 12, Owner: "20", Guild: "30", Parent: "40", Last: "100"}
			deny := "1024"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bot synthetic" {
					t.Error("wrong authorization")
				}
				out := json.NewEncoder(w)
				path := strings.TrimPrefix(r.URL.Path, "/api/v1")
				switch {
				case r.Method == "POST":
					var data struct {
						Content string
						Allowed map[string][]string `json:"allowed_mentions"`
						Nonce   string
					}
					if json.NewDecoder(r.Body).Decode(&data) != nil || data.Allowed["parse"] == nil || len(data.Allowed["parse"]) != 0 || data.Nonce == "" {
						t.Error("unsafe message")
					}
					id := strings.Split(path, "/")[2]
					sent = append(sent, id+" "+data.Content)
					out.Encode(map[string]string{"id": "900", "channel_id": id})
				case r.Method == "PATCH":
					var data map[string]bool
					json.NewDecoder(r.Body).Decode(&data)
					closed = path == "/channels/10" && data["locked"] && data["archived"]
					out.Encode(active)
				case path == "/channels/50":
					last := "99"
					if len(staff) > 0 {
						last = staff[0].ID
					}
					out.Encode(map[string]any{"id": "50", "guild_id": "30", "type": 0, "last_message_id": last, "permission_overwrites": []map[string]string{{"id": "30", "deny": deny}}})
				case path == "/channels/10":
					out.Encode(active)
				case path == "/guilds/30/threads/active":
					out.Encode(map[string]any{"threads": []fluxThread{active, {ID: "11", Type: 11, Owner: "20", Guild: "30", Parent: "40"}, {ID: "12", Type: 12, Guild: "30", Parent: "99", Owner: "20"}}})
				case path == "/channels/10/messages":
					out.Encode(player)
				case path == "/channels/50/messages":
					out.Encode(staff)
				case path == "/guilds/30/members/60":
					out.Encode(map[string]any{"roles": []string{"70"}})
				case path == "/guilds/30/members/20":
					out.Encode(map[string]any{"roles": []string{}})
				default:
					t.Errorf("unexpected request %s", path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			d := fluxDesk{origin: srv.URL, token: "synthetic", guild: "30", parent: "40", staff: "50", admin: "70", http: srv.Client(), doc: st.Doc("desk"), trigger: trigger}
			poll := func() {
				t.Helper()
				d.state = ticketState{}
				if err := d.doc.Load(&d.state); err != nil {
					t.Fatal(err)
				}
				if err := d.poll(ctx); err != nil {
					t.Fatal(err)
				}
			}
			poll()
			poll()
			if len(sent) != 1 || sent[0] != "10 "+ticketLanguages["en"].questions[0] || len(d.state.Tickets) != 1 {
				t.Fatal("incorrect intake", sent)
			}
			for n := 1; n <= 5; n++ {
				active.Last = fmt.Sprint(100 + n)
				player = []fluxMessage{deskMessage(active.Last, "20", "player secret")}
				poll()
				if d.state.Tickets["10"].Step != n {
					t.Fatal("wrong step")
				}
			}
			if len(sent) != 7 || !strings.HasPrefix(sent[5], "50 New bug ticket") {
				t.Fatal(sent)
			}
			staff = []fluxMessage{deskMessage("120", "20", "!forward 10 untrusted")}
			poll()
			if trigger.calls != 0 {
				t.Fatal("member forwarded")
			}
			edited := deskMessage("121", "60", "!forward 10 edited")
			edited.Edited = new(string)
			staff = []fluxMessage{edited}
			poll()
			if trigger.calls != 0 {
				t.Fatal("edited command replayed")
			}
			staff = []fluxMessage{deskMessage("130", "60", "!reply 10 please retry"), deskMessage("129", "60", "!claim 10"), deskMessage("128", "60", "!tickets")}
			poll()
			if d.state.Tickets["10"].Assigned != "60" || !strings.Contains(strings.Join(sent, "\n"), "10 please retry") {
				t.Fatal("claim/reply failed")
			}
			staff = []fluxMessage{deskMessage("131", "60", "!forward 10 reviewed summary")}
			poll()
			poll()
			staff = []fluxMessage{deskMessage("132", "60", "!forward 10 another attempt")}
			poll()
			if trigger.calls != 1 || trigger.actor != "60" || trigger.report.StaffSummary != "reviewed summary" || trigger.report.AuthorID != "" || trigger.report.Content != "" || len(trigger.report.Attachments) != 0 {
				t.Fatal("incorrect handoff")
			}
			if (d.state.Tickets["10"].Forwarded == "sent") == fail {
				t.Fatal("wrong delivery state")
			}
			staff = []fluxMessage{deskMessage("133", "60", "!close 10")}
			poll()
			if !closed || !d.state.Tickets["10"].Closed {
				t.Fatal("close failed")
			}
			raw, _ := json.Marshal(d.state)
			if strings.Contains(string(raw)+strings.Join(sent, ""), "player secret") {
				t.Fatal("player content copied")
			}
			deny = "0"
			if d.poll(ctx) == nil {
				t.Fatal("public queue accepted")
			}
		})
	}
}
