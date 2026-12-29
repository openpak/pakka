package publisher

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"pakka/internal/store"
)

func fluxService(t *testing.T, dir string) *Service {
	t.Helper()
	st, err := store.OpenFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Store: st, Categories: map[string]bool{CatAnnounce: true}}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fluxConfig(origin string) func(string) string {
	env := map[string]string{"PAKKA_FLUXER_ORIGIN": origin, "PAKKA_FLUXER_BOT_TOKEN": "test-only", "PAKKA_FLUXER_UPDATES_CHANNEL": "42"}
	return func(k string) string { return env[k] }
}

func TestFluxerOptIn(t *testing.T) {
	s := fluxService(t, t.TempDir())
	if f, err := s.NewFluxer(func(string) string { return "" }, "1"); f != nil || err != nil {
		t.Fatal("default should be disabled")
	}
	for _, origin := range []string{"", "http://example.org", "https://user@example.org", "https://example.org/api", "https://example.org?x=y"} {
		if f, err := s.NewFluxer(fluxConfig(origin), "1"); f != nil || err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
	if f, err := s.NewFluxer(fluxConfig("https://example.org"), "../"); f != nil || err == nil {
		t.Fatal("invalid source")
	}
}

func TestFluxerDelivery(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	type message struct {
		Content  string
		Nonce    string
		Mentions struct {
			Parse   []string
			Replied bool `json:"replied_user"`
		} `json:"allowed_mentions"`
	}
	messages := make(chan message, 12)
	mode := make(chan string, 12)
	for _, step := range []string{"writable", "redirect", "read", "429", "read", "mismatch", "read", "ok", "read", "ok"} {
		mode <- step
	}
	close(mode)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bot test-only" {
			t.Error("wrong authorization")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/42":
			switch <-mode {
			case "redirect":
				http.Redirect(w, r, "/unexpected", http.StatusFound)
				return
			case "writable":
				io.WriteString(w, `{"id":"42","guild_id":"7","type":0}`)
				return
			}
			io.WriteString(w, `{"id":"42","guild_id":"7","type":0,"permission_overwrites":[{"type":0,"id":"7","deny":"2048","allow":"0"}]}`)
		case "POST /api/v1/channels/42/messages":
			var m message
			if json.NewDecoder(r.Body).Decode(&m) != nil || m.Mentions.Parse == nil || len(m.Mentions.Parse) != 0 || m.Mentions.Replied || m.Nonce == "" || len(m.Nonce) > 32 {
				t.Error("invalid payload")
			}
			messages <- m
			switch <-mode {
			case "429":
				http.Error(w, "test-only", 429)
			case "mismatch":
				io.WriteString(w, `{"id":"100","channel_id":"43"}`)
			default:
				io.WriteString(w, `{"id":"100","channel_id":"42"}`)
			}
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()
	start := func() *Fluxer {
		f, err := fluxService(t, dir).NewFluxer(fluxConfig(ts.URL), "10")
		if err != nil {
			t.Fatal(err)
		}
		f.client.Transport = ts.Client().Transport
		return f
	}
	f := start()
	batch := []PublicAnnouncement{{ID: 3, Text: "third"}, {ID: 2, Text: "@everyone second"}, {ID: 1, Text: "old"}, {ID: 2, Text: "duplicate"}}
	if err := f.Sync(ctx, batch[2:3]); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"writable", "redirect", "429", "mismatch"} {
		if err := f.Sync(ctx, batch); err == nil || strings.Contains(err.Error(), "test-only") {
			t.Fatalf("failure mode %s: %v", phase, err)
		}
	}
	if err := f.Sync(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 4 {
		t.Fatalf("%d sends", len(messages))
	}
	first, second, third, last := <-messages, <-messages, <-messages, <-messages
	if first.Content != "@everyone second" || second.Nonce != first.Nonce || third.Nonce != first.Nonce || last.Content != "third" || last.Nonce == first.Nonce {
		t.Fatal("retry or ordering mismatch")
	}
	f = start()
	if err := f.Sync(ctx, batch); err != nil || len(messages) != 0 {
		t.Fatal("restart replay")
	}
	f.service.cfg.Categories[CatAnnounce] = false
	next := []PublicAnnouncement{{ID: 4, Text: "new"}}
	if err := f.Sync(ctx, next); err != nil {
		t.Fatal(err)
	}
	f.service.cfg.Categories[CatAnnounce] = true
	f.service.Kill("staff")
	if err := f.Sync(ctx, next); err != nil || len(messages) != 0 {
		t.Fatal("kill or category bypass")
	}
	if log := fmt.Sprint(f.service.audit.Recent(20)); strings.Contains(log, "test-only") || strings.Contains(log, "@everyone") || !strings.Contains(log, "published") {
		t.Fatal("audit redaction or missing delivery")
	}
}

func TestFluxerAuditFailure(t *testing.T) {
	dir := t.TempDir()
	f, err := fluxService(t, dir).NewFluxer(fluxConfig("https://127.0.0.1:1"), "10")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir+"/publisher-audit.jsonl", 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(context.Background(), []PublicAnnouncement{{ID: 1, Text: "post"}}); err == nil || !strings.Contains(err.Error(), "audit log") {
		t.Fatal(err)
	}
}

func TestFluxerCorrectionsAndImageRetry(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	var calls []string
	var attempt int
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","deny":"2048","allow":"0"}]}`)
			return
		}
		var body io.Reader = r.Body
		attachments := "[]"
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			defer r.MultipartForm.RemoveAll()
			body = strings.NewReader(r.FormValue("payload_json"))
			file, h, err := r.FormFile("files[0]")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)
			if string(data) != "fixture" || h.Filename != "openpak-update.png" {
				t.Error("wrong attachment")
			}
			attachments = `[{"filename":"openpak-update.png"}]`
		}
		var data struct {
			Content  string
			Mentions struct{ Parse []string } `json:"allowed_mentions"`
		}
		if json.NewDecoder(body).Decode(&data) != nil || data.Mentions.Parse == nil || len(data.Mentions.Parse) != 0 {
			t.Error("mentions not suppressed")
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		id := "100"
		if data.Content == "later" {
			if attachments != "[]" {
				w.WriteHeader(413)
				return
			}
			id = "101"
		}
		if r.Method == "PATCH" {
			attempt++
			if attempt == 1 {
				w.WriteHeader(429)
				return
			}
			if attempt == 2 {
				id = "unexpected"
			}
		}
		fmt.Fprintf(w, `{"id":"%s","channel_id":"42","attachments":%s}`, id, attachments)
	}))
	defer ts.Close()
	open := func() *Fluxer {
		f, err := fluxService(t, dir).NewFluxer(fluxConfig(ts.URL), "10")
		if err != nil {
			t.Fatal(err)
		}
		f.client.Transport = ts.Client().Transport
		return f
	}
	f := open()
	if err := f.cursor.Save(uint64(123)); err != nil {
		t.Fatal(err)
	}
	reads := 0
	art := &AnnouncementArt{ID: "2345", Read: func(context.Context) ([]byte, string, error) {
		reads++
		if reads == 1 {
			return nil, "", fmt.Errorf("private signed URL")
		}
		return []byte("fixture"), "png", nil
	}}
	posts := []PublicAnnouncement{{ID: 123, Text: "baseline"}, {ID: 124, Text: "announcement", Art: art}}
	sync := func(wantErr bool) {
		t.Helper()
		if err := f.Sync(ctx, posts); (err != nil) != wantErr {
			t.Fatalf("sync failed: %v", err)
		}
	}
	sync(false)
	f = open()
	sync(true)
	posts = append(posts, PublicAnnouncement{ID: 125, Text: "later", Art: art})
	sync(true)
	posts[2].Art = nil
	sync(false)
	sync(false)
	posts[1].Text = "correction"
	sync(false)
	posts[1].Art = nil
	sync(false)
	sync(false)
	if reads != 5 || len(calls) != 8 || calls[3] != calls[0] || calls[0] != "POST /api/v1/channels/42/messages" || calls[2] != calls[0] {
		t.Fatalf("unexpected retries %v %d", calls, reads)
	}
	for i, c := range calls {
		if i != 0 && i != 2 && i != 3 && c != "PATCH /api/v1/channels/42/messages/100" {
			t.Fatalf("wrong correction target %v", calls)
		}
	}
	var raw json.RawMessage
	if err := f.receipts.Load(&raw); err != nil || strings.Contains(string(raw), "correction") || strings.Contains(fmt.Sprint(f.service.audit.Recent(20)), "private signed URL") {
		t.Fatal("receipt or audit leaked content")
	}
}

func TestFluxerShopSubscriptions(t *testing.T) {
	const single = "## ⬆️ eShop Update: App (1.2)\n\n**App** has been updated to **1.2** on the OpenPak eShop. Update from the eShop to play the latest version."
	const digest = "## ⬆️ OpenPak eShop: 2 Homebrew Updates\n\nNew updates are available now on the OpenPak eShop. Update from the eShop to play the latest versions."
	const listing = "## 🆕 New on OpenPak eShop: App (1.0)\n\nAlso check eShop updates."
	type message struct {
		Content  string
		Mentions struct{ Parse, Roles, Users []string } `json:"allowed_mentions"`
	}
	sent := make(chan message, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/42":
			fmt.Fprint(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","allow":"0","deny":"2048"}]}`)
		case "GET /api/v1/guilds/7":
			fmt.Fprint(w, `{"id":"7","features":["SELF_ASSIGNABLE_ROLES_ENABLED"],"roles":[{"id":"8","name":"eShop","permissions":"0"},{"id":"9","name":"eShop","permissions":"8"}],"self_assignable_role_sections":[{"required_role_ids":[],"roles":[{"id":"8"},{"id":"9"}]}]}`)
		case "POST /api/v1/channels/42/messages", "PATCH /api/v1/channels/42/messages/100":
			var msg message
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Error(err)
			}
			sent <- msg
			fmt.Fprint(w, `{"channel_id":"42","id":"100"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	env := map[string]string{"PAKKA_FLUXER_ESHOP_ROLE": "8", "PAKKA_FLUXER_GUILD": "7", "PAKKA_FLUXER_UPDATES_SCOPE": "eshop"}
	svc := fluxService(t, t.TempDir())
	config := func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return fluxConfig(server.URL)(k)
	}
	f, err := svc.NewFluxer(config, "13")
	if err != nil {
		t.Fatal(err)
	}
	f.client.Transport = server.Client().Transport
	syncFeed := func(posts ...PublicAnnouncement) {
		t.Helper()
		if err := f.Sync(context.Background(), posts); err != nil {
			t.Fatal(err)
		}
	}
	syncFeed(PublicAnnouncement{ID: 1, Text: single})
	syncFeed(PublicAnnouncement{ID: 1, Text: single}, PublicAnnouncement{ID: 2, Text: listing}, PublicAnnouncement{ID: 3, Text: "A quoted update\n" + single})
	if len(sent) != 0 {
		t.Fatal("baseline or unrelated announcement was posted")
	}
	for i, text := range []string{single, digest} {
		post := PublicAnnouncement{ID: uint64(i + 4), Text: text}
		syncFeed(post)
		syncFeed(post)
		if len(sent) != 1 {
			t.Fatal("expected one new update")
		}
		got := <-sent
		if got.Content != text+"\n\n<@&8>" || len(got.Mentions.Parse) != 0 || len(got.Mentions.Users) != 0 || len(got.Mentions.Roles) != 1 || got.Mentions.Roles[0] != "8" {
			t.Fatalf("bad allowlist: %+v", got)
		}
		post.Text += "\nCorrection"
		syncFeed(post)
		if len(sent) != 1 {
			t.Fatal("expected one correction")
		}
		got = <-sent
		if len(got.Mentions.Roles) != 0 || strings.Contains(got.Content, "<@") {
			t.Fatal("correction pinged role")
		}
	}
	f.eshopRole = "9"
	if err := f.Sync(context.Background(), []PublicAnnouncement{{ID: 6, Text: single}}); err == nil || len(sent) > 0 {
		t.Fatal("privileged role accepted")
	}
	for _, role := range []string{"7", "", "8><@&7"} {
		env["PAKKA_FLUXER_ESHOP_ROLE"] = role
		if _, err := svc.NewFluxer(config, "13"); err == nil {
			t.Fatal("accepted invalid role")
		}
	}
}

func TestAnnouncementInterests(t *testing.T) {
	for tag, want := range map[string]string{
		"ACNH": "Switch|Animal Crossing: New Horizons", "Animal Crossing: New Horizons": "Switch|Animal Crossing: New Horizons",
		"Mario Kart 8": "Wii U|Mario Kart 8", "Mario Kart 8 Deluxe": "Switch|Mario Kart 8 Deluxe",
		"Wii": "Wii", "Harbor": "Community Emulators|Harbor", "Marina": "Community Emulators|Marina",
		"OpenVerse": "OpenVerse", "eShop": "", "Moderator": "", "everyone": "", "<@&8>": "", "ACNH] [Switch": "",
	} {
		if got := strings.Join(announcementInterests("## ["+tag+"] News\nMore"), "|"); got != want {
			t.Errorf("%s: %q", tag, got)
		}
	}
	for _, raw := range []string{"## [ACNH]  ", "## Title\n## [ACNH] News", "## [Switch] [Staff] News", "## [Switch](url)", "[Switch] News"} {
		if announcementInterests(raw) != nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestFluxerInterestScope(t *testing.T) {
	type message struct {
		Content  string
		Mentions struct{ Parse, Roles, Users []string } `json:"allowed_mentions"`
	}
	sent := make(chan message, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/channels/42":
			fmt.Fprint(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","allow":"0","deny":"2048"}]}`)
		case "GET /api/v1/guilds/7":
			fmt.Fprint(w, `{"id":"7","features":["SELF_ASSIGNABLE_ROLES_ENABLED"],"roles":[{"id":"16","name":"Community Emulators","permissions":"0"},{"id":"8","name":"eShop","permissions":"0"},{"id":"11","name":"Switch","permissions":"0"},{"id":"12","name":"Animal Crossing: New Horizons","permissions":"0"},{"id":"13","name":"DS","permissions":"0"},{"id":"14","name":"Wii U","permissions":"8"},{"id":"15","name":"3DS","permissions":"0","mentionable":true}],"self_assignable_role_sections":[{"required_role_ids":[],"roles":[{"id":"16"},{"id":"11"},{"id":"12"},{"id":"14"},{"id":"15"},{"id":"8"}]}]}`)
		case "POST /api/v1/channels/42/messages", "PATCH /api/v1/channels/42/messages/100":
			var msg message
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Error(err)
			}
			sent <- msg
			fmt.Fprint(w, `{"channel_id":"42","id":"100"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	f, err := fluxService(t, t.TempDir()).NewFluxer(func(k string) string {
		switch k {
		case "PAKKA_FLUXER_ESHOP_ROLE":
			return "8"
		case "PAKKA_FLUXER_GUILD":
			return "7"
		case "PAKKA_FLUXER_UPDATES_SCOPE":
			return "interests"
		}
		return fluxConfig(server.URL)(k)
	}, "13")
	if err != nil {
		t.Fatal(err)
	}
	f.client.Transport = server.Client().Transport
	syncFeed := func(post PublicAnnouncement) {
		t.Helper()
		if err := f.Sync(context.Background(), []PublicAnnouncement{post}); err != nil {
			t.Fatal(err)
		}
	}
	post := PublicAnnouncement{ID: 1, Text: "## [ACNH] Island news"}
	syncFeed(post)
	syncFeed(PublicAnnouncement{ID: 2, Text: "Unrelated news"})
	post.ID = 3
	syncFeed(post)
	syncFeed(post)
	if len(sent) != 1 {
		t.Fatal("expected one announcement")
	}
	m := <-sent
	if m.Content != post.Text+"\n\n<@&11> <@&12>" || strings.Join(m.Mentions.Roles, ",") != "11,12" || len(m.Mentions.Parse)+len(m.Mentions.Users) != 0 {
		t.Fatal("unexpected audience")
	}
	post.Text += "\nCorrection"
	syncFeed(post)
	post.Edited = true
	post.ID = 4
	syncFeed(post)
	if len(sent) != 2 {
		t.Fatal("missing updates")
	}
	for len(sent) > 0 {
		m = <-sent
		if len(m.Mentions.Roles) > 0 || strings.Contains(m.Content, "<@") {
			t.Fatal("edit notified subscribers")
		}
	}
	release := PublicAnnouncement{ID: 5, Text: "## [Community Emulators] LemoNX (1.0)\n\n## [ACNH] Not an audience"}
	syncFeed(release)
	syncFeed(release)
	if len(sent) != 1 {
		t.Fatal("expected one emulator announcement")
	}
	if m := <-sent; m.Content != release.Text+"\n\n<@&16>" || strings.Join(m.Mentions.Roles, ",") != "16" || len(m.Mentions.Parse)+len(m.Mentions.Users) != 0 {
		t.Fatal("wrong emulator audience")
	}
	for _, name := range []string{"DS", "Wii U", "3DS", "Harbor"} {
		if err := f.Sync(context.Background(), []PublicAnnouncement{{ID: 6, Text: "## [" + name + "] News"}}); err == nil || len(sent) != 0 {
			t.Errorf("accepted unsafe or incomplete group %s", name)
		}
	}
}

func TestAnnouncementRequiresOpenSubscription(t *testing.T) {
	for _, tc := range []struct{ name, features, section string }{
		{"disabled", "[]", `"required_role_ids":[]`},
		{"restricted", `["SELF_ASSIGNABLE_ROLES_ENABLED"]`, `"required_role_ids":["21"]`},
		{"unknown", `["SELF_ASSIGNABLE_ROLES_ENABLED"]`, `"required_role_ids":null`},
		{"capped", `["SELF_ASSIGNABLE_ROLES_ENABLED"]`, `"required_role_ids":[],"max_roles":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/channels/42":
					fmt.Fprint(w, `{"id":"42","guild_id":"7","type":5,"permission_overwrites":[{"type":0,"id":"7","allow":"0","deny":"2048"}]}`)
				case "GET /api/v1/guilds/7":
					fmt.Fprintf(w, `{"id":"7","features":%s,"roles":[{"id":"11","name":"Switch","permissions":"0"},{"id":"12","name":"Animal Crossing: New Horizons","permissions":"0"}],"self_assignable_role_sections":[{"required_role_ids":[],"max_roles":null,"roles":[{"id":"11"}]},{%s,"roles":[{"id":"12"}]}]}`, tc.features, tc.section)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			f, err := fluxService(t, t.TempDir()).NewFluxer(func(k string) string {
				switch k {
				case "PAKKA_FLUXER_ESHOP_ROLE":
					return "8"
				case "PAKKA_FLUXER_GUILD":
					return "7"
				case "PAKKA_FLUXER_UPDATES_SCOPE":
					return "interests"
				}
				return fluxConfig(server.URL)(k)
			}, "13")
			if err != nil {
				t.Fatal(err)
			}
			f.client.Transport = server.Client().Transport
			_, err = f.send(context.Background(), PublicAnnouncement{ID: 1, Text: "## [ACNH] Island news"}, updateReceipt{}, false)
			if err == nil || err.Error() != "invalid Community subscription role" {
				t.Fatalf("expected role refusal, got %v", err)
			}
		})
	}
}
