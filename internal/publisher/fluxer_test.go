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
