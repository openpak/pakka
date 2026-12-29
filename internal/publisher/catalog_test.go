// SPDX-License-Identifier: AGPL-3.0-only

package publisher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pakka/internal/eshop"
)

type testCatalog []eshop.Title

func (c testCatalog) Titles(context.Context) ([]eshop.Title, error) { return c, nil }

func TestCatalogUpdates(t *testing.T) {
	type message struct {
		Content, Nonce string
		Allowed        struct{ Parse, Roles, Users []string } `json:"allowed_mentions"`
	}
	sent := make(chan message, 16)
	var status atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/42":
			fmt.Fprint(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","allow":"0","deny":"2048"}]}`)
		case "GET /api/v1/guilds/7":
			fmt.Fprint(w, `{"id":"7","roles":[{"id":"8","name":"eShop","permissions":"0"}],"self_assignable_role_sections":[{"roles":[{"id":"8"}]}]}`)
		case "POST /api/v1/channels/42/messages":
			var m message
			if json.NewDecoder(r.Body).Decode(&m) != nil || strings.Join(m.Allowed.Roles, ",") != "8" || m.Allowed.Parse == nil || len(m.Allowed.Parse)+len(m.Allowed.Users) != 0 || !strings.HasSuffix(m.Content, "<@&8>") || m.Nonce == "" {
				t.Error("wrong role or missing nonce")
			}
			sent <- m
			if code := status.Load(); code != 0 {
				w.WriteHeader(int(code))
				return
			}
			fmt.Fprint(w, `{"channel_id":"42","id":"100"}`)
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	env := map[string]string{"PAKKA_FLUXER_ESHOP_SOURCE": "catalog", "PAKKA_FLUXER_ESHOP_ROLE": "8", "PAKKA_FLUXER_GUILD": "7", "PAKKA_FLUXER_UPDATES_SCOPE": "interests"}
	config := func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return fluxConfig(server.URL)(k)
	}
	start := func() *CatalogUpdates {
		s := fluxService(t, dir)
		c, err := s.NewCatalogUpdates(config, "https://store.invalid", func(v string) string { return strings.ReplaceAll(v, "private-field", "[internal]") })
		if err != nil || c == nil {
			t.Fatal(err)
		}
		c.sink.client.Transport = server.Client().Transport
		return c
	}
	c := start()
	ctx := t.Context()
	items := testCatalog{{Published: true, TitleID: "a", Version: 1, Name: "Alpha", Changelog: "unreviewed"}, {Published: false, TitleID: "b", Version: 1, Name: "Beta"}}
	poll := func(want bool, count int) {
		t.Helper()
		err := c.poll(ctx, items)
		if (err == nil) != want || len(sent) != count {
			t.Fatalf("posts=%d want %d, error=%v", len(sent), count, err)
		}
	}
	invalid := testCatalog{items[0], items[0]}
	if c.poll(ctx, invalid) == nil || c.poll(ctx, testCatalog{}) == nil {
		t.Fatal("invalid baseline accepted")
	}
	poll(true, 0)
	items[1].Published = true
	items[1].Version = 2
	poll(true, 0)
	items[0].Version = 2
	poll(true, 1)
	one := <-sent
	if !isEshopUpdate(one.Content) || !strings.Contains(one.Content, "Alpha") || strings.Contains(one.Content, "unreviewed") {
		t.Fatal("unexpected single announcement")
	}
	c = start()
	poll(true, 0)
	items[0].Version = 1
	poll(true, 0)
	items[0].Version = 2
	poll(true, 0)
	items[0].Version = 3
	items[1].Version = 3
	items[0].Name = "private-field"
	items[1].Name = "@everyone"
	items[1].VersionLabel = "https://invalid"
	status.Store(429)
	poll(false, 1)
	rejected := <-sent
	status.Store(0)
	c = start()
	poll(true, 1)
	digest := <-sent
	if !strings.Contains(digest.Content, "2 Homebrew Updates") || strings.Contains(digest.Content, "@everyone") || strings.Contains(digest.Content, "https") || strings.Contains(digest.Content, "private-field") || digest.Nonce != rejected.Nonce || digest.Content != rejected.Content {
		t.Fatal("unsafe or unstable digest")
	}
	mirror := func(s *Service) {
		f, err := s.NewFluxer(config, "13")
		if err != nil {
			t.Fatal(err)
		}
		f.client.Transport = server.Client().Transport
		if err := f.Sync(ctx, []PublicAnnouncement{{ID: 1, Text: "baseline"}}); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(ctx, []PublicAnnouncement{{ID: 2, Text: eshop.UpdateAnnouncement(items)}}); err != nil || len(sent) != 0 {
			t.Fatal("mirrored a native update", err)
		}
	}
	mirror(c.sink.service)
	mirror(fluxService(t, dir)) // Rollback must not replay a skipped copy.
	status.Store(503)
	items[0].Version = 4
	poll(false, 1)
	c = start()
	status.Store(0)
	poll(false, 1)
	c.sink.service.Kill("test")
	poll(true, 1)
}

func TestCatalogOptIn(t *testing.T) {
	for _, source := range []string{"", "discord", "typo", "catalog"} {
		s := fluxService(t, t.TempDir())
		c, err := s.NewCatalogUpdates(func(k string) string {
			if k == "PAKKA_FLUXER_ESHOP_SOURCE" {
				return source
			}
			return ""
		}, "", nil)
		if c != nil || (err != nil) != (source == "typo" || source == "catalog") {
			t.Fatal(source)
		}
	}
}
