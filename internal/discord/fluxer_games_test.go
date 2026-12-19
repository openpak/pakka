// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/store"
)

func TestGamesThreadLifecycle(t *testing.T) {
	now := time.Now()
	game := forumGame{ID: 7, Kind: "title", Console: "Switch", Status: "live", Name: "Trial @everyone", Verse: "https://verse.openpak.org/communities/123", Art: "//example.org/file"}
	var creates, edits, archives int

	var thread map[string]any
	var starter map[string]any
	locked := true
	killed := false
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := json.NewEncoder(w)
		if r.URL.Path == "/catalogue" {
			if r.Header.Get("Authorization") != "" {
				t.Error("credential sent to catalogue")
			}
			out.Encode(map[string]any{"items": []forumGame{game}})
			return
		}
		if r.Header.Get("Authorization") != "Bot synthetic" || r.Header.Get("X-Publish-Key") != "" {
			t.Error("wrong bot credential")
		}
		var payload map[string]any
		if r.Method != "GET" && json.NewDecoder(r.Body).Decode(&payload) != nil {
			t.Error("missing body")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/30":
			deny := "0"
			if locked {
				deny = "2048"
			}
			fmt.Fprintf(w, `{"id":"30","guild_id":"10","type":15,"name":"games","permission_overwrites":[{"id":"10","deny":"%s","allow":"0"}],"available_tags":[{"name":"Switch","id":"50"},{"name":"Live","id":"51"},{"name":"Beta","id":"52"},{"name":"Ended","id":"53"}]}`, deny)
		case "GET /api/v1/guilds/10/threads/active":
			var active []any
			if thread != nil {
				active = append(active, thread)
			}
			out.Encode(map[string]any{"threads": active})
		case "POST /api/v1/channels/30/threads":
			creates++
			starter = payload["message"].(map[string]any)
			content := starter["content"].(string)
			if !strings.HasPrefix(content, "OpenPak game · 7\n") || strings.Contains(content, "@") || strings.Contains(content, "Fluxer") || !strings.Contains(content, "OpenPak Community") || len(starter["embeds"].([]any)) != 0 || fmt.Sprint(payload["applied_tags"]) != "[51 50]" {
				t.Error(starter)
			}
			thread = map[string]any{"name": payload["name"], "type": 11, "guild_id": "10", "parent_id": "30", "owner_id": "20", "id": "40"}
			out.Encode(thread)
		case "GET /api/v1/channels/40/messages/40":
			out.Encode(starter)
		case "GET /api/v1/channels/40":
			out.Encode(thread)
		case "PATCH /api/v1/channels/40":
			if payload["locked"] == true && payload["archived"] == true {
				archives++
			}
		case "PATCH /api/v1/channels/40/messages/40":
			edits++
			starter = payload
		default:
			t.Error(r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := fluxGames{doc: st.Doc("games"), killed: func() bool { return killed }, catalogue: srv.URL + "/catalogue", desk: &fluxDesk{origin: srv.URL, http: srv.Client(), token: "synthetic", guild: "10", botID: "20", forum: "30"}}
	tick := func() {
		t.Helper()
		if err := c.tick(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	locked = false
	if c.tick(t.Context(), now) == nil {
		t.Fatal("unlocked")
	}
	locked = true
	killed = true
	tick()
	killed = false
	tick()
	tick()
	if creates != 1 || edits != 0 {
		t.Fatal("duplicate")
	}
	// Retry after a lost creation receipt.
	c.doc = st.Doc("restarted")
	tick()
	if creates != 1 || edits != 1 {
		t.Fatal("recovery")
	}
	game.Status = "beta"
	now = now.Add(time.Hour)
	tick()
	if edits != 2 || !strings.Contains(starter["content"].(string), "Beta") {
		t.Fatal("phase")
	}
	game.Status = "unknown"
	now = now.Add(time.Hour)
	tick()
	if archives != 0 {
		t.Fatal("unexpected status archived game")
	}
	game.Status = "planned"
	now = now.Add(time.Hour)
	tick()
	tick()
	if archives != 1 || strings.Contains(starter["content"].(string), "!game") {
		t.Fatal("withdrawal")
	}
}
