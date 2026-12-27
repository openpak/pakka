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

	"pakka/internal/publisher"
	"pakka/internal/store"
)

func TestCalendarThreadLifecycle(t *testing.T) {
	t.Run("chat", func(t *testing.T) { calendarLifecycle(t, false) })
	t.Run("pakka", func(t *testing.T) { calendarLifecycle(t, true) })
}
func calendarLifecycle(t *testing.T, direct bool) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	event := FluxEvent{ID: "special/searchtest", Game: "Splatoon 3", Title: "Splatfest · @everyone", Detail: "Team A vs Team B", Start: now.Add(time.Hour), End: now.Add(8 * time.Hour), Code: "123412341234"}
	feed := FluxCalendarFeed{Checked: now, Events: []FluxEvent{event}}
	var creates, edits, archives int
	var notices []string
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
		if r.URL.Path == "/internal/community/calendar" {
			if direct {
				t.Error("direct publication called Chat")
			}
			if r.Header.Get("X-Publish-Key") != "feed" || r.Header.Get("Authorization") != "" {
				t.Error("wrong feed credential")
			}
			out.Encode(feed)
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
			fmt.Fprintf(w, `{"id":"30","guild_id":"10","type":15,"name":"calendar","permission_overwrites":[{"id":"10","deny":"%s","allow":"0"}],"available_tags":[{"name":"Upcoming","id":"50"},{"name":"Live","id":"51"},{"name":"Cancelled","id":"52"},{"name":"Ended","id":"53"}]}`, deny)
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
			if strings.Contains(content, "@") || strings.Contains(content, "1234") || !strings.Contains(content, "<t:") || !strings.Contains(content, "Follow") || !strings.Contains(content, "!remind 1ccb91c44047") {
				t.Error(content)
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
		case "POST /api/v1/channels/40/messages":
			notices = append(notices, payload["content"].(string))
			fmt.Fprint(w, `{"id":"88","channel_id":"40"}`)
		default:
			t.Error(r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := fluxCalendar{eventGroups: true, reminders: true, doc: st.Doc("cal"), killed: func() bool { return killed }, cfg: publisher.Config{ChatURL: srv.URL, ChatKey: "feed", Categories: map[string]bool{publisher.CatSplatfest: true}}, desk: &fluxDesk{origin: srv.URL, http: srv.Client(), token: "synthetic", guild: "10", botID: "20", forum: "30"}}
	if direct {
		c.cfg.ChatURL, c.cfg.ChatKey = "", ""
		c.direct = func(context.Context) FluxCalendarFeed { return feed }
	}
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
	feed.Checked = now.Add(-3 * time.Minute)
	if c.tick(t.Context(), now) == nil || creates != 0 {
		t.Fatal("stale")
	}
	feed.Checked = now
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
	feed.Events = []FluxEvent{}
	tick()
	if archives != 0 || len(notices) != 0 {
		t.Fatal("inferred cancellation")
	}
	event.Start = now.Add(30 * time.Minute)
	feed.Events = []FluxEvent{event}
	tick()
	tick()
	now = event.Start
	feed.Checked = now
	tick()
	tick()
	if !strings.Contains(starter["content"].(string), "!lobby event 1ccb91c44047") || len(notices) != 2 || !strings.Contains(notices[1], "!lobby event 1ccb91c44047") {
		t.Fatal("missing event group command")
	}
	c.eventGroups = false
	tick()
	if strings.Contains(starter["content"].(string), "!lobby event") || len(notices) != 2 {
		t.Fatal("group toggle")
	}
	feed.Cancelled = []string{event.ID}
	feed.Events = []FluxEvent{}
	tick()
	tick()
	if creates != 1 || archives != 1 || len(notices) != 3 || !strings.Contains(notices[0], "Schedule changed") || !strings.Contains(notices[1], "live now") || !strings.Contains(notices[2], "cancelled") {
		t.Fatal(creates, archives, notices)
	}
}

func TestCalendarOfficialCup(t *testing.T) {
	start := time.Now()
	e := FluxEvent{ID: "Mario Kart 8 · Wii U/21", Game: "Mario Kart 8 · Wii U", Title: "Winter Cup", Code: "123412341234", Start: start, End: start.Add(time.Hour)}
	_, msg := e.card("Live")
	if !strings.Contains(msg["content"].(string), "1234-1234-1234") {
		t.Fatal(msg)
	}
	e.Code = "@everyone"
	_, msg = e.card("Upcoming")
	if strings.Contains(msg["content"].(string), "@everyone") {
		t.Fatal("unsafe code")
	}
	e.Game = "other"
	if e.category() != "" {
		t.Fatal("unknown game")
	}
}
