// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
