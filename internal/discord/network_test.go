// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNetworkCommand(t *testing.T) {
	b := Bot{ops: map[string]bool{"ops": true}, modRoles: map[string]bool{"staff": true}}
	in := Incoming{GuildID: "server", AuthorID: "member", ChannelID: "ops", Roles: []string{"staff"}}
	var calls atomic.Int32
	key := strings.Repeat("x", 32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+key || r.URL.Path != "/internal/network" {
			t.Error("wrong request")
		}
		fmt.Fprint(w, `{"title":"mk8d","transport":"switch-nex","counters":{"punch_failed":7},"secret":"never output"}`)
	}))
	defer s.Close()
	t.Setenv("PAKKA_NETWORK_TARGETS", fmt.Sprintf(`{"mk8d":%q,"wrong":%q}`, s.URL, s.URL))
	t.Setenv("PAKKA_NETWORK_DIAGNOSTICS_KEY", key)
	run := func(i Incoming, title string) string { return b.cmdNetwork(context.Background(), i, []string{title}) }
	other := in
	other.ChannelID = "public"
	run(other, "mk8d")
	other = in
	other.Roles = nil
	run(other, "mk8d")
	run(in, "https://invalid")
	run(in, "unlisted")
	if calls.Load() != 0 {
		t.Fatal("unapproved request")
	}
	if got := run(in, "mk8d"); !strings.Contains(got, "7 failed") || strings.Contains(got, "never output") {
		t.Fatal(got)
	}
	if !strings.Contains(run(in, "wrong"), "unavailable") {
		t.Fatal("wrong title accepted")
	}
}

func TestNetworkTransportSummaries(t *testing.T) {
	b := Bot{ops: map[string]bool{"ops": true}, modRoles: map[string]bool{"staff": true}}
	in := Incoming{GuildID: "server", AuthorID: "member", ChannelID: "ops", Roles: []string{"staff"}}
	t.Setenv("PAKKA_NETWORK_DIAGNOSTICS_KEY", strings.Repeat("x", 32))
	for _, tc := range []struct{ transport, want string }{
		{"ice", "5 shared"}, {"nex", "3 relay requests"}, {"natneg", "2 malformed"}, {"unknown", "unsupported"},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"title":"game","transport":%q,"counters":{"ice_shared":5,"native_requests":3,"invalid_reports":2}}`, tc.transport)
			}))
			defer srv.Close()
			t.Setenv("PAKKA_NETWORK_TARGETS", fmt.Sprintf(`{"game":%q}`, srv.URL))
			if got := b.cmdNetwork(context.Background(), in, []string{"game"}); !strings.Contains(got, tc.want) {
				t.Fatal(got)
			}
		})
	}
}

func TestPrivateNetworkOrigins(t *testing.T) {
	for _, tc := range []struct {
		origin string
		podman bool
	}{
		{"http://openpak-test:21013", true}, {"http://host.containers.internal:22152", true},
		{"http://openpak-other:21013", false}, {"http://openpak-test", false},
		{"http://example.org:21013", false}, {"http://openpak-test:21013/other", false},
	} {
		u, err := url.Parse(tc.origin)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("PAKKA_NETWORK_PODMAN", "")
		if networkOrigin(u, "test") {
			t.Fatal("unexpected bridge access")
		}
		t.Setenv("PAKKA_NETWORK_PODMAN", "1")
		if networkOrigin(u, "test") != tc.podman {
			t.Fatal(tc.origin)
		}
	}
}

func TestLocalNetworkOrigins(t *testing.T) {
	for origin, want := range map[string]bool{"unix://test": true, "unix://other": false, "unix://test:80": false, "unix://test/tmp": false, "unix:///other": false} {
		u, err := url.Parse(origin)
		if err != nil {
			t.Fatal(err)
		}
		if networkOrigin(u, "test") != want {
			t.Fatal(origin)
		}
	}
}

func TestTerrariaSocketScope(t *testing.T) {
	if !matchesNetworkTitle("terraria-wiiu", "terraria", "nex", true) || matchesNetworkTitle("terraria-wiiu", "terraria", "ice", true) || matchesNetworkTitle("terraria-wiiu", "terraria", "nex", false) || matchesNetworkTitle("other", "terraria", "nex", true) {
		t.Fatal("Terraria platform mismatch")
	}
}
