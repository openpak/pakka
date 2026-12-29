// SPDX-License-Identifier: AGPL-3.0-only

package publisher

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestFluxerStaffBulletins(t *testing.T) {
	var mu sync.Mutex
	type message struct {
		Content, Nonce string
		Allowed        struct{ Parse, Roles, Users []string } `json:"allowed_mentions"`
	}
	var writes []message
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot test-only" {
			t.Error("wrong credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/42":
			fmt.Fprint(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","allow":"0","deny":"2048"}]}`)
		case "GET /api/v1/guilds/7":
			fmt.Fprint(w, `{"id":"7","features":["SELF_ASSIGNABLE_ROLES_ENABLED"],"roles":[{"id":"11","name":"Switch","permissions":"0"},{"id":"12","name":"Animal Crossing: New Horizons","permissions":"0"}],"self_assignable_role_sections":[{"required_role_ids":[],"roles":[{"id":"11"},{"id":"12"}]}]}`)
		case "POST /api/v1/channels/42/messages", "PATCH /api/v1/channels/42/messages/100":
			var m message
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			writes = append(writes, m)
			switch {
			case strings.HasSuffix(m.Content, "uncertain"):
				fmt.Fprint(w, `{}`)
				return
			case strings.HasSuffix(m.Content, "rejected"):
				w.WriteHeader(429)
				return
			}
			fmt.Fprint(w, `{"id":"100","channel_id":"42"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	env := map[string]string{"PAKKA_COMMUNITY_BULLETIN_TARGET": "fluxer", "PAKKA_FLUXER_GUILD": "7", "PAKKA_FLUXER_ESHOP_ROLE": "8", "PAKKA_FLUXER_UPDATES_SCOPE": "interests"}
	start := func() *Service {
		s := fluxService(t, dir)
		s.Notify = func(string) { t.Error("unexpected Discord dependency") }
		err := s.ConfigureBulletins(func(k string) string {
			if v, ok := env[k]; ok {
				return v
			}
			return fluxConfig(server.URL)(k)
		})
		if err != nil || !s.BulletinsEnabled() {
			t.Fatal("bulletins unavailable", err)
		}
		s.bulletins.sink.client.Transport = server.Client().Transport
		return s
	}
	s := start()
	ctx := t.Context()
	author := Staff("web:author")
	reviewer := Staff("web:reviewer")
	a := Action{Category: CatAnnounce, Tool: ToolChat, Bulletin: "island", Title: "[ACNH] Event", Body: "Sunday", Revision: 1}
	draft := func() string {
		t.Helper()
		out, err := s.Submit(ctx, author, a, false)
		if err != nil || out.DraftID == "" {
			t.Fatal(err)
		}
		return out.DraftID
	}
	approve := func(want bool) {
		t.Helper()
		_, err := s.Approve(ctx, reviewer, draft())
		if (err == nil) != want {
			t.Fatalf("expected success %t: %v", want, err)
		}
	}
	id := draft()
	d, _ := s.Queue().Get(id)
	if !strings.Contains(d.Preview, "Switch Animal Crossing: New Horizons") || !strings.Contains(d.Preview, "channels/42") {
		t.Fatal("missing audience or destination")
	}
	if _, err := s.Approve(ctx, author, id); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, Staff("discord:42"), id); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.ApproveEdited(ctx, reviewer, id, Edit{Title: "[Harbor] Event"}); !errors.Is(err, ErrBadAction) {
		t.Fatal("reviewer changed audience", err)
	}
	if _, err := s.Approve(ctx, reviewer, id); err != nil {
		t.Fatal(err)
	}
	s = start()
	if draft() != id {
		t.Fatal("duplicate did not reuse published draft")
	}
	if result, err := s.publishChat(ctx, d.Action); err != nil || result.Refs["post"] != "100" {
		t.Fatal("missing durable receipt", err)
	}
	conflict := d.Action
	conflict.Body = "Monday"
	if _, err := s.publishChat(ctx, conflict); err == nil {
		t.Fatal("accepted conflicting body")
	}
	a.Body = "Monday"
	if _, err := s.Submit(ctx, author, a, false); !errors.Is(err, ErrBadAction) {
		t.Fatal("duplicate revision with changed text", err)
	}
	a.Revision = 3
	approve(false)
	a.Revision = 2
	approve(true)
	a.Title = "More news"
	a.Bulletin = "second"
	a.Revision = 1
	a.Body = "uncertain"
	approve(false)
	s = start()
	approve(false) // Missing confirmation must not cause another POST.
	a.Bulletin = "third"
	a.Body = "rejected"
	approve(false)
	a.Body = "Tuesday"
	approve(true)
	a.Bulletin = "fourth"
	id = draft()
	env["PAKKA_FLUXER_UPDATES_CHANNEL"] = "43"
	s = start()
	if _, err := s.Approve(ctx, reviewer, id); !errors.Is(err, ErrNotConfigured) {
		t.Fatal("destination changed", err)
	}
	if _, err := s.Submit(ctx, author, a, false); !errors.Is(err, ErrBadAction) {
		t.Fatal("reused old destination", err)
	}
	delete(env, "PAKKA_FLUXER_UPDATES_CHANNEL")
	env["PAKKA_FLUXER_GUILD"] = "9"
	env["PAKKA_FLUXER_ESHOP_ROLE"] = ""
	env["PAKKA_FLUXER_UPDATES_SCOPE"] = ""
	s = start()
	a.Bulletin = "wrong-guild"
	approve(false)
	env["PAKKA_FLUXER_GUILD"] = "7"
	env["PAKKA_FLUXER_ESHOP_ROLE"] = "8"
	env["PAKKA_FLUXER_UPDATES_SCOPE"] = "interests"
	s = start()
	s.Kill("test")
	if _, err := s.Approve(ctx, reviewer, id); !errors.Is(err, ErrKilled) {
		t.Fatal("kill switch", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 5 {
		t.Fatalf("unexpected writes: %d", len(writes))
	}
	if writes[0].Nonce == "" || strings.Join(writes[0].Allowed.Roles, ",") != "11,12" || writes[0].Content != "## [ACNH] Event\n\nSunday\n\n<@&11> <@&12>" {
		t.Fatal("wrong create")
	}
	if writes[1].Nonce != "" || writes[1].Content != "## [ACNH] Event\n\nMonday" {
		t.Fatal("wrong correction")
	}
	for i, m := range writes {
		if m.Allowed.Parse == nil || len(m.Allowed.Parse)+len(m.Allowed.Users) != 0 || i != 0 && len(m.Allowed.Roles) != 0 {
			t.Fatal("unexpected mention")
		}
	}
}

func TestFluxerBulletinsFailClosed(t *testing.T) {
	s := fluxService(t, t.TempDir())
	s.cfg.ChatURL, s.cfg.ChatKey = "https://chat.invalid", "test"
	if s.ConfigureBulletins(func(k string) string {
		if k == "PAKKA_COMMUNITY_BULLETIN_TARGET" {
			return "fluxer"
		}
		return ""
	}) == nil || s.BulletinsEnabled() {
		t.Fatal("invalid destination fell back to chat")
	}
}
