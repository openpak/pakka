package memberroles

import (
	"context"
	"fmt"
	d "github.com/bwmarrin/discordgo"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestOwnership(t *testing.T) {
	m := &d.Member{User: &d.User{ID: "player"}, Roles: []string{"manual"}}
	owned := ownership{}
	roles := map[string]string{verified: "v", "Switch": "manual", "Splatoon 2": "game", "Admin": "admin"}
	linked := membership{Linked: true, Platforms: []string{"Switch", "Admin"}, Games: []string{"Splatoon 2", "Admin"}}
	change := func(id string, add bool) error {
		if id == "admin" || id == "manual" {
			t.Fatalf("unexpected role %s", id)
		}
		if add {
			m.Roles = append(m.Roles, id)
		} else {
			m.Roles = slices.DeleteFunc(m.Roles, func(k string) bool { return k == id })
		}
		return nil
	}
	for _, state := range []membership{linked, linked, {}} {
		if err := reconcile(m, state, roles, owned, change); err != nil {
			t.Fatal(err)
		}
		if state.Linked && len(m.Roles) != 3 {
			t.Fatal(m.Roles)
		}
	}
	if len(owned) != 0 || !slices.Equal(m.Roles, []string{"manual"}) {
		t.Fatal(m.Roles, owned)
	}
}
func TestSnapshot(t *testing.T) {
	for _, body := range []string{`{}`, `{"members":null}`, `{"members":[{}]}`, `{"members":[]}{}`, `{"members":[]}`, `{"members":[{"discord_id":"123456789012345678","linked":true,"platforms":[],"games":[]}]}`} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/internal/discord/memberships" || r.Header.Get("Authorization") != "Bearer test" {
				t.Error("wrong request")
			}
			fmt.Fprint(w, body)
		}))
		_, err := snapshot(context.Background(), s.URL, "test", "123456789012345678")
		s.Close()
		if (err == nil) != (body == `{"members":[]}` || len(body) > 80) {
			t.Error(body, err)
		}
	}
}
func TestDangerousRoles(t *testing.T) {
	bot := &d.Member{Roles: []string{"bot"}}
	role := &d.Role{ID: "v", Name: verified, Position: 1}
	all := []*d.Role{role, {ID: "bot", Position: 2}}
	accepted := func(channels ...*d.Channel) bool {
		return (layout{}).availableRoles([]string{verified}, channels, all, bot)[0] == "v"
	}
	if !accepted() || accepted(&d.Channel{PermissionOverwrites: []*d.PermissionOverwrite{{ID: "v", Allow: d.PermissionViewChannel}}}) {
		t.Error("channel overrides")
	}
	role.Permissions = d.PermissionAdministrator
	if accepted() {
		t.Error("admin")
	}
	role.Permissions = 0
	all = append(all, &d.Role{ID: "duplicate", Name: verified, Position: 1})
	if accepted() {
		t.Error("ambiguous")
	}
}
