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
	"time"

	"pakka/internal/tickets"
)

func TestBoardHealthAndLobbies(t *testing.T) {
	var n fluxNetwork
	if err := json.Unmarshal([]byte(`{"Total":4,"Down":1,"Networks":[{"Title":"Shared","Total":2,"Up":1},{"Title":"Switch","Total":2,"Up":2}],"Issues":[{"Name":"Accounts","Network":"Shared"}]}`), &n); err != nil {
		t.Fatal(err)
	}
	status, alerts := networkCards(n)
	if !strings.Contains(status, "Switch") || strings.Contains(alerts, "Switch") || !strings.Contains(alerts, "Accounts") || !strings.Contains(status, "1 of 4") {
		t.Fatal(status, alerts)
	}
	n.Networks = nil
	if status, alerts = networkCards(n); !strings.Contains(status, "unknown") || !strings.Contains(alerts, "unknown") {
		t.Fatal(status, alerts)
	}
	var v tickets.LobbyBoard
	if !strings.Contains(lobbyCard(v), "unavailable") {
		t.Fatal("outage presented as empty")
	}
	v.Total = 3
	v.Responding = 2
	if !strings.Contains(lobbyCard(v), "No occupied") {
		t.Fatal(lobbyCard(v))
	}
	if err := json.Unmarshal([]byte(`{"Games":[{"Title":"@everyone **hello**","Rooms":1,"Players":2,"Capacity":4}]}`), &v); err != nil {
		t.Fatal(err)
	}
	if s := lobbyCard(v); strings.Contains(s, "@") || !strings.Contains(s, "2/4") || !strings.Contains(s, "2/3") {
		t.Fatal(s)
	}
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = strings.Repeat("x", 100)
	}
	if s := boardLines("header", lines); len(s) > 1900 || !strings.Contains(s, "more") {
		t.Fatal(len(s))
	}
}

func TestFluxerBoardAccessAndRefresh(t *testing.T) {
	calls := 0
	history := "[]"
	extra := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot synthetic" {
			t.Error("wrong credentials")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/10":
			fmt.Fprintf(w, `{"id":"10","guild_id":"20","name":"alerts","type":0,"permission_overwrites":[{"id":"20","deny":"1024","allow":"0"},{"id":"30","allow":"1024","deny":"0"}%s]}`, extra)
		case "GET /api/v1/channels/10/messages":
			fmt.Fprint(w, history)
		case "POST /api/v1/channels/10/messages", "PATCH /api/v1/channels/10/messages/40":
			if (calls == 0) != (r.Method == "POST") {
				t.Error("duplicate card")
			}
			var body struct {
				Content  string
				Mentions struct{ Parse []string } `json:"allowed_mentions"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Mentions.Parse == nil || len(body.Mentions.Parse) > 0 || !strings.Contains(body.Content, "Checked") {
				t.Error("invalid card")
			}
			calls++
			history = fmt.Sprintf(`[{"id":"40","author":{"id":"50","bot":true},"content":%q}]`, body.Content)
			fmt.Fprint(w, `{"id":"40","channel_id":"10"}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	now := time.Unix(1000, 0)
	refresh := func() error {
		b := fluxBoards{desk: &fluxDesk{origin: srv.URL, token: "synthetic", guild: "20", admin: "30", botID: "50", http: srv.Client()}, channels: map[string]string{"alerts": "10"}}
		return b.publish(context.Background(), "alerts", "1 check failing", now)
	}
	for i := 0; i < 2; i++ {
		if err := refresh(); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Minute)
	if err := refresh(); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	extra = `,{"id":"300","allow":"1024","deny":"0"}`
	if refresh() == nil || calls != 2 {
		t.Fatal("unexpected viewer accepted")
	}
	extra = ""
	history = strings.Replace(history, `"id":"50"`, `"id":"60"`, 1)
	if refresh() == nil || calls != 2 {
		t.Fatal("modified wrong author")
	}
}
