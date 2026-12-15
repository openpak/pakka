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
	batch := []PublicAnnouncement{{3, "third"}, {2, "@everyone second"}, {1, "old"}, {2, "duplicate"}}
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
	next := []PublicAnnouncement{{4, "new"}}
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
	if err := f.Sync(context.Background(), []PublicAnnouncement{{1, "post"}}); err == nil || !strings.Contains(err.Error(), "audit log") {
		t.Fatal(err)
	}
}
