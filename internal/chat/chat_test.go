package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"pakka/internal/store"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pakka/internal/agy"
)

const testKey = "service-key"

// fakeSite stands in for the website's private tool surface: it resolves a
// grant to an account and answers only for that account.
type fakeSite struct {
	mu     sync.Mutex
	grants map[string]string // grant -> account
	seen   []string          // grants presented, in order
	data   map[string]map[string]string
	fail   bool
}

func newSite() *fakeSite {
	return &fakeSite{
		grants: map[string]string{"g-a": "acct-a", "g-b": "acct-b", "g-child": "acct-child"},
		data: map[string]map[string]string{
			"acct-a":     {"eligibility": `{"eligible":true}`, "consoles": `{"consoles":["Switch"]}`, "friends": `{"count":4}`, "rewards": `{"balance":250}`, "status": `{"services":"all up"}`},
			"acct-b":     {"eligibility": `{"eligible":true}`, "consoles": `{"consoles":["Wii U","3DS"]}`, "friends": `{"count":9}`, "rewards": `{"balance":7}`, "status": `{"services":"all up"}`},
			"acct-child": {"eligibility": `{"eligible":false}`, "consoles": `{"consoles":["Switch"]}`},
		},
	}
}

func (f *fakeSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	g := r.Header.Get("X-Pakka-Grant")
	f.seen = append(f.seen, g)
	acct, ok := f.grants[g]
	if !ok {
		http.Error(w, "no grant", http.StatusUnauthorized)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/internal/pakka/tool/")
	body, ok := f.data[acct][name]
	if !ok {
		http.Error(w, "no", http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, body)
}

// scriptModel calls the named tools in its first turn (with the given raw
// arguments) and answers with their results in the second.
type scriptModel struct {
	calls []agy.ToolCall
	turn  int
	final func(msgs []agy.Message) string
}

func (m *scriptModel) Complete(_ context.Context, msgs []agy.Message, _ []agy.Tool) (agy.Message, error) {
	m.turn++
	if m.turn == 1 && len(m.calls) > 0 {
		return agy.Message{Role: agy.RoleAssistant, ToolCalls: m.calls}, nil
	}
	out := "hello there from Pakka"
	if m.final != nil {
		out = m.final(msgs)
	}
	return agy.Message{Role: agy.RoleAssistant, Content: out}, nil
}

type rig struct {
	svc  *Service
	ts   *httptest.Server
	site *fakeSite
}

func newRig(t *testing.T, model *scriptModel, mod func(*Config)) *rig {
	t.Helper()
	site := newSite()
	ws := httptest.NewServer(site)
	t.Cleanup(ws.Close)
	cfg := Config{Key: testKey, WebsiteURL: ws.URL, StateDir: t.TempDir(), Retention: time.Hour,
		MaxConversations: 3, BurstPerMinute: 100, DailyCap: 100, DiagnosesPerHour: 1, MaxMessageChars: 200, MaxConcurrent: 4}
	if mod != nil {
		mod(&cfg)
	}
	var m *scriptModel = model
	agent := &Agent{Website: NewWebsite(ws.URL, testKey), Diagnose: func(context.Context, string) (string, error) { return `{"finding":"ok"}`, nil }}
	if m != nil {
		agent.Model = m
	}
	svc, err := New(cfg, agent, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Mount(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &rig{svc: svc, ts: ts, site: site}
}

func (r *rig) do(t *testing.T, method, path, key, acct, grant string, body any) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, r.ts.URL+path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if acct != "" {
		req.Header.Set("X-Account-Id", acct)
	}
	if grant != "" {
		req.Header.Set("X-Pakka-Grant", grant)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (r *rig) as(t *testing.T, acct, grant, method, path string, body any) (int, string) {
	return r.do(t, method, path, testKey, acct, grant, body)
}

func mustConv(t *testing.T, r *rig, acct, grant string) string {
	t.Helper()
	if c, b := r.as(t, acct, grant, "POST", "/v1/chat/consent", nil); c != 200 {
		t.Fatalf("consent: %d %s", c, b)
	}
	c, b := r.as(t, acct, grant, "POST", "/v1/chat/conversations", nil)
	if c != 201 {
		t.Fatalf("create: %d %s", c, b)
	}
	var v struct{ ID string }
	_ = json.Unmarshal([]byte(b), &v)
	return v.ID
}

func TestAuthRejectsSpoofedIdentity(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	if c, _ := r.do(t, "GET", "/v1/chat/conversations", "", "acct-a", "", nil); c != 401 {
		t.Errorf("no key: %d", c)
	}
	if c, _ := r.do(t, "GET", "/v1/chat/conversations", "guess", "acct-a", "", nil); c != 401 {
		t.Errorf("wrong key: %d", c)
	}
	if c, _ := r.do(t, "GET", "/v1/chat/conversations", testKey, "", "", nil); c != 400 {
		t.Errorf("no account: %d", c)
	}
	// A client-side header cannot stand in for the service key.
	req, _ := http.NewRequest("GET", r.ts.URL+"/v1/chat/conversations", nil)
	req.Header.Set("X-Account-Id", "acct-a")
	req.Header.Set("X-Pakka-Key", testKey)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 401 {
		t.Errorf("alt header accepted: %d", resp.StatusCode)
	}
}

func TestChatDisabledWithoutKey(t *testing.T) {
	r := newRig(t, &scriptModel{}, func(c *Config) { c.Key = "" })
	if c, _ := r.do(t, "GET", "/v1/chat/conversations", "", "acct-a", "", nil); c != 503 {
		t.Errorf("got %d", c)
	}
}

func TestConversationsAreIsolatedAndDeletable(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	id := mustConv(t, r, "acct-a", "g-a")
	path := "/v1/chat/conversations/" + id
	if c, _ := r.as(t, "acct-b", "g-b", "GET", path, nil); c != 404 {
		t.Errorf("b reads a: %d", c)
	}
	if c, _ := r.as(t, "acct-b", "g-b", "DELETE", path, nil); c != 404 {
		t.Errorf("b deletes a: %d", c)
	}
	if c, _ := r.as(t, "acct-b", "g-b", "POST", path+"/messages", map[string]string{"text": "hi"}); c != 403 && c != 404 {
		t.Errorf("b sends to a: %d", c)
	}
	if _, b := r.as(t, "acct-b", "g-b", "GET", "/v1/chat/conversations", nil); strings.Contains(b, id) {
		t.Errorf("b lists a's conversation")
	}
	if c, _ := r.as(t, "acct-a", "g-a", "DELETE", path, nil); c != 200 {
		t.Errorf("owner delete: %d", c)
	}
	if c, _ := r.as(t, "acct-a", "g-a", "GET", path, nil); c != 404 {
		t.Errorf("after delete: %d", c)
	}
	if _, b := r.as(t, "acct-a", "g-a", "GET", "/v1/chat/conversations", nil); strings.Contains(b, id) {
		t.Errorf("deleted conversation still listed")
	}
}

func TestDeleteRemovesFile(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	id := mustConv(t, r, "acct-a", "g-a")
	r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hi"})
	r.as(t, "acct-a", "g-a", "DELETE", "/v1/chat/conversations/"+id, nil)
	st, err := NewStore(store.MustFiles(r.svc.cfg.StateDir), 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get("acct-a", id); err == nil {
		t.Error("conversation survived a reload after delete")
	}
}

func TestChildAndUnknownAccountsNeverChat(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	for _, p := range []string{"/v1/chat/consent", "/v1/chat/conversations"} {
		if c, _ := r.as(t, "acct-child", "g-child", "POST", p, nil); c != 403 {
			t.Errorf("child %s: %d", p, c)
		}
	}
	if _, b := r.as(t, "acct-child", "g-child", "GET", "/v1/chat/state", nil); !strings.Contains(b, `"eligible":false`) {
		t.Errorf("state: %s", b)
	}
	// No grant: age cannot be determined, so refuse.
	if c, _ := r.as(t, "acct-a", "", "POST", "/v1/chat/consent", nil); c != 403 {
		t.Errorf("no grant: %d", c)
	}
	// Unknown grant, and the website being down, both fail closed.
	if c, _ := r.as(t, "acct-a", "g-nope", "POST", "/v1/chat/consent", nil); c != 403 {
		t.Errorf("unknown grant: %d", c)
	}
	r.site.fail = true
	if c, _ := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/consent", nil); c != 403 {
		t.Errorf("website down: %d", c)
	}
	r.site.fail = false
	// An account that was eligible and chatted, then turns ineligible, is refused on send.
	id := mustConv(t, r, "acct-a", "g-a")
	r.site.mu.Lock()
	r.site.data["acct-a"]["eligibility"] = `{"eligible":false}`
	r.site.mu.Unlock()
	if c, _ := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hi"}); c != 403 {
		t.Errorf("send after becoming ineligible: %d", c)
	}
}

func TestChatBlockedUntilAccepted(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	if c, b := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations", nil); c != 403 || !strings.Contains(b, "consent_required") {
		t.Fatalf("create before consent: %d %s", c, b)
	}
	r.as(t, "acct-a", "g-a", "POST", "/v1/chat/consent", nil)
	id := mustConv(t, r, "acct-a", "g-a")
	r.as(t, "acct-a", "g-a", "DELETE", "/v1/chat/consent", nil)
	if c, b := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hi"}); c != 403 || !strings.Contains(b, "consent_required") {
		t.Errorf("send after withdrawing: %d %s", c, b)
	}
}

func TestSendStreamsAndStores(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	id := mustConv(t, r, "acct-a", "g-a")
	c, b := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hello"})
	if c != 200 || !strings.Contains(b, "event: delta") || !strings.Contains(b, "event: done") {
		t.Fatalf("stream: %d %s", c, b)
	}
	_, b = r.as(t, "acct-a", "g-a", "GET", "/v1/chat/conversations/"+id, nil)
	if !strings.Contains(b, "hello there from Pakka") || !strings.Contains(b, `"title":"hello"`) {
		t.Errorf("not stored: %s", b)
	}
	if c, _ := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": strings.Repeat("x", 201)}); c != 400 {
		t.Errorf("too long: %d", c)
	}
}

func TestRateLimitsBurstAndDaily(t *testing.T) {
	r := newRig(t, &scriptModel{}, func(c *Config) { c.BurstPerMinute = 2; c.DailyCap = 3 })
	// Keep both simulated windows on the same UTC day, even near midnight.
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r.svc.limits.now = func() time.Time { return now }
	id := mustConv(t, r, "acct-a", "g-a")
	send := func(acct, grant, cid string) int {
		c, _ := r.as(t, acct, grant, "POST", "/v1/chat/conversations/"+cid+"/messages", map[string]string{"text": "hi"})
		return c
	}
	if send("acct-a", "g-a", id) != 200 || send("acct-a", "g-a", id) != 200 {
		t.Fatal("first two should pass")
	}
	if c := send("acct-a", "g-a", id); c != 429 {
		t.Errorf("burst: %d", c)
	}
	// Another account has its own budget.
	idB := mustConv(t, r, "acct-b", "g-b")
	if c := send("acct-b", "g-b", idB); c != 200 {
		t.Errorf("b limited by a: %d", c)
	}
	now = now.Add(2 * time.Minute)
	if c := send("acct-a", "g-a", id); c != 200 {
		t.Errorf("after window: %d", c)
	}
	now = now.Add(2 * time.Minute)
	if c, b := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hi"}); c != 429 || !strings.Contains(b, "daily_cap") {
		t.Errorf("daily cap: %d %s", c, b)
	}
}

func TestConversationCountLimit(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	mustConv(t, r, "acct-a", "g-a")
	mustConv(t, r, "acct-a", "g-a")
	mustConv(t, r, "acct-a", "g-a")
	if c, _ := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations", nil); c != 409 {
		t.Errorf("limit: %d", c)
	}
}

func TestToolsActOnlyForTheGrantAccount(t *testing.T) {
	// The model tries to name another account in every way it can; the tools
	// take no such argument, so the website only ever sees acct-a's grant.
	var final string
	model := &scriptModel{
		calls: []agy.ToolCall{
			{ID: "1", Function: agy.FunctionCall{Name: "my_consoles", Arguments: `{"account":"acct-b","account_id":"acct-b","grant":"g-b"}`}},
			{ID: "2", Function: agy.FunctionCall{Name: "my_rewards", Arguments: `{"account":"acct-b"}`}},
			{ID: "3", Function: agy.FunctionCall{Name: "my_friends", Arguments: `{"id":"acct-b"}`}},
			{ID: "4", Function: agy.FunctionCall{Name: "my_account_of_someone_else", Arguments: `{}`}},
		},
		final: func(msgs []agy.Message) string {
			var sb strings.Builder
			for _, m := range msgs {
				if m.Role == agy.RoleTool {
					sb.WriteString(m.Content + "|")
				}
			}
			final = sb.String()
			return "done"
		},
	}
	r := newRig(t, model, nil)
	id := mustConv(t, r, "acct-a", "g-a")
	r.site.mu.Lock()
	r.site.seen = nil
	r.site.mu.Unlock()
	if c, b := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "what do I have?"}); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	r.site.mu.Lock()
	defer r.site.mu.Unlock()
	for _, g := range r.site.seen {
		if g != "g-a" {
			t.Errorf("tool presented grant %q", g)
		}
	}
	if !strings.Contains(final, "Switch") || !strings.Contains(final, "250") || strings.Contains(final, "Wii U") || strings.Contains(final, "7}") {
		t.Errorf("tool results: %s", final)
	}
	if !strings.Contains(final, "unknown tool") {
		t.Errorf("unknown tool ran: %s", final)
	}
}

func TestWebsiteToolAllowlist(t *testing.T) {
	w := NewWebsite("http://127.0.0.1:1", testKey)
	for _, n := range []string{"password", "../x", "account", "delete"} {
		if _, err := w.Tool(context.Background(), "g", n); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%q: %v", n, err)
		}
	}
}

func TestDiagnosisIsLimited(t *testing.T) {
	var outs []string
	model := &scriptModel{
		calls: []agy.ToolCall{{ID: "1", Function: agy.FunctionCall{Name: "diagnose_connection", Arguments: `{"symptoms":"x"}`}},
			{ID: "2", Function: agy.FunctionCall{Name: "diagnose_connection", Arguments: `{"symptoms":"x"}`}}},
		final: func(msgs []agy.Message) string {
			for _, m := range msgs {
				if m.Role == agy.RoleTool {
					outs = append(outs, m.Content)
				}
			}
			return "ok"
		},
	}
	r := newRig(t, model, nil) // one diagnosis per hour
	id := mustConv(t, r, "acct-a", "g-a")
	r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "can't connect"})
	if len(outs) != 2 || !strings.Contains(outs[0], "finding") || !strings.Contains(outs[1], "limit reached") {
		t.Errorf("outs: %v", outs)
	}
}

func TestSanitizeAndModelOnlySeesRedactedText(t *testing.T) {
	cases := map[string]string{
		"mail me at jane.doe@example.com":           "[email]",
		"my code is SW-1234-5678-9ABC":              "[friend code]",
		"3ds 1234-5678-9012":                        "[friend code]",
		"from 192.168.1.20 and 2001:db8:0:0:1::1":   "[ip]",
		"acct 3f2b8c1e-aaaa-4bbb-8ccc-1234567890ab": "[id]",
		"serial XAW10012345678":                     "[serial]",
		"call +49 170 1234567":                      "[number]",
		"my password is hunter2":                    "[secret]",
	}
	for in, want := range cases {
		out := Sanitize(in)
		if !strings.Contains(out, want) {
			t.Errorf("%q -> %q, want %s", in, out, want)
		}
		for _, leak := range []string{"jane.doe", "1234-5678", "192.168", "hunter2", "XAW1001", "3f2b8c1e", "170 1234"} {
			if strings.Contains(out, leak) {
				t.Errorf("%q leaked %q: %q", in, leak, out)
			}
		}
	}
	var seen string
	model := &scriptModel{final: func(msgs []agy.Message) string {
		for _, m := range msgs {
			seen += m.Content
		}
		return "ok"
	}}
	r := newRig(t, model, nil)
	id := mustConv(t, r, "acct-a", "g-a")
	r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "my email is jane.doe@example.com bEaReR fake-token.abc+def/=="})
	if strings.Contains(seen, "jane.doe") || strings.Contains(seen, "fake-token") || !strings.Contains(seen, "[token]") {
		t.Errorf("unexpected model input: %s", seen)
	}
	// The player's own transcript keeps what they typed.
	if _, b := r.as(t, "acct-a", "g-a", "GET", "/v1/chat/conversations/"+id, nil); !strings.Contains(b, "jane.doe") {
		t.Errorf("transcript altered: %s", b)
	}
}

func TestPurgeExpired(t *testing.T) {
	st, _ := NewStore(nil, 5)
	c, _ := st.Create("a")
	now := time.Now().Add(48 * time.Hour)
	st.clock = func() time.Time { return now }
	if n, err := st.Purge(24 * time.Hour); err != nil || n != 1 {
		t.Errorf("purged %d", n)
	}
	if _, err := st.Get("a", c.ID); err == nil {
		t.Error("still there")
	}
}

func TestDocsSearch(t *testing.T) {
	idx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"docs":[{"location":"players/switch/setup/","title":"Switch setup","text":"<p>Install the OpenPak patcher on your Switch &amp; reboot.</p>"},{"location":"contributors/patcher/","title":"Patcher internals","text":"Install the OpenPak patcher via switch-nexd."},{"location":"self-host/setup/","title":"Self-host setup","text":"Install the OpenPak patcher self-hosted."},{"location":"x/","title":"Other","text":"nothing"}]}`)
	}))
	defer idx.Close()
	d := NewDocs(idx.URL, "https://docs.example/")
	out := d.Search(context.Background(), "install patcher")
	if !strings.Contains(out, "https://docs.example/players/switch/setup/") || strings.Contains(out, "<p>") || strings.Contains(out, "Other") || strings.Contains(out, "contributors/") || strings.Contains(out, "self-host/") {
		t.Errorf("%s", out)
	}
}

func TestToolSchemasSerialiseForTheAPI(t *testing.T) {
	b, err := json.Marshal(tools())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"required":null`) {
		t.Errorf("a tool schema carries required:null, which the model API rejects: %s", b)
	}
}

func TestEraseAccountRemovesOnlyThatAccountsChats(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	a := mustConv(t, r, "acct-a", "g-a")
	b := mustConv(t, r, "acct-b", "g-b")
	if c, _ := r.as(t, "acct-a", "g-a", "DELETE", "/v1/chat/account", nil); c != 200 {
		t.Fatalf("erase: %d", c)
	}
	if c, _ := r.as(t, "acct-a", "g-a", "GET", "/v1/chat/conversations/"+a, nil); c != 404 {
		t.Errorf("erased conversation readable: %d", c)
	}
	if c, _ := r.as(t, "acct-b", "g-b", "GET", "/v1/chat/conversations/"+b, nil); c != 200 {
		t.Errorf("other account lost its chat: %d", c)
	}
	if c, _ := r.as(t, "acct-a", "g-a", "DELETE", "/v1/chat/account", nil); c != 200 {
		t.Errorf("repeat erase: %d", c)
	}
	st, _ := NewStore(store.MustFiles(r.svc.cfg.StateDir), 3)
	if _, err := st.Get("acct-a", a); err == nil {
		t.Error("conversation survived reload")
	}
}

func TestStorageFailuresAndRetry(t *testing.T) {
	dir := t.TempDir()
	r := newRig(t, nil, func(c *Config) { c.StateDir = dir })
	id := mustConv(t, r, "acct-a", "g-a")
	check := func(method, path string, want int) {
		t.Helper()
		if got, body := r.as(t, "acct-a", "g-a", method, "/v1/chat/"+path, nil); got != want {
			t.Fatalf("%s %s: %d %s", method, path, got, body)
		}
	}
	block := func(path string) func() {
		t.Helper()
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("blocked"), 0600); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path+".saved", path); err != nil {
				t.Fatal(err)
			}
		}
	}
	restore := block(filepath.Join(dir, "chat"))
	check("DELETE", "conversations/"+id, 503)
	if _, err := r.svc.store.Purge(-time.Hour); err == nil {
		t.Fatal("purge ignored failure")
	}
	check("DELETE", "account", 503)
	check("GET", "conversations/"+id, 200)
	restore()
	check("POST", "consent", 200)
	restore = block(dir)
	check("DELETE", "consent", 503)
	if r.svc.consents.Accepted("acct-a") {
		t.Fatal("withdrawal should immediately block use")
	}
	check("POST", "consent", 503)
	if r.svc.consents.Accepted("acct-a") {
		t.Fatal("failed acceptance enabled chat")
	}
	restore()
	check("DELETE", "account", 200)
	ds := store.MustFiles(dir)
	consents, err := NewConsents(ds)
	if err != nil || consents.Accepted("acct-a") {
		t.Fatal("consent after restart", err)
	}
	st, err := NewStore(ds, 3)
	if err != nil {
		t.Fatal(err)
	}
	if list, err := st.List("acct-a"); err != nil || len(list) != 0 {
		t.Fatal("conversation after restart", err)
	}
}

func TestBusyDoesNotSpendQuota(t *testing.T) {
	r := newRig(t, &scriptModel{}, func(c *Config) { c.MaxConcurrent = 1; c.DailyCap = 1 })
	id := mustConv(t, r, "acct-a", "g-a")
	send := func() int {
		code, _ := r.as(t, "acct-a", "g-a", "POST", "/v1/chat/conversations/"+id+"/messages", map[string]string{"text": "hello"})
		return code
	}
	r.svc.sem <- struct{}{}
	if code := send(); code != 503 {
		t.Fatal(code)
	}
	<-r.svc.sem
	if code := send(); code != 200 {
		t.Fatal(code)
	}
}

func TestPostgresTranscriptMigration(t *testing.T) {
	url := os.Getenv("PAKKA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires scratch Postgres")
	}
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	account := newID()
	defer db.ChatDeleteAccount(account)
	st, err := NewStore(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.Create(account)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create(account); err != ErrLimit {
		t.Fatal(err)
	}
	c.Messages = []Message{{Role: RoleUser, Text: "legacy"}}
	if err = st.persist(&c); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"second", "third"} {
		if err = st.Append(account, c.ID, Message{Role: RoleUser, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	st, err = NewStore(db, 1)
	if err != nil || len(st.byID) != 0 {
		t.Fatal(err)
	}
	list, err := st.List(account)
	if err != nil || len(list) != 1 || len(list[0].Messages) != 0 {
		t.Fatal(list, err)
	}
	got, err := st.Get(account, c.ID)
	if err != nil || len(got.Messages) != 3 || got.Messages[0].Text != "legacy" {
		t.Fatal(got, err)
	}
	got, err = st.read(account, c.ID, 1)
	if err != nil || len(got.Messages) != 1 || got.Messages[0].Text != "third" {
		t.Fatal(got, err)
	}
	if err = st.Append("other", c.ID, Message{}); err != ErrNotFound {
		t.Fatal(err)
	}
	if n, err := st.EraseAccount(account); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err = st.Get(account, c.ID); err != ErrNotFound {
		t.Fatal(err)
	}
}

func TestWithdrawalCancelsOnlyOwner(t *testing.T) {
	r := newRig(t, &scriptModel{}, nil)
	a := mustConv(t, r, "acct-a", "g-a")
	b := mustConv(t, r, "acct-b", "g-b")
	first, cancel := context.WithCancel(context.Background())
	defer cancel()
	second, other := context.WithCancel(context.Background())
	defer other()
	r.svc.busy.Store(a, activeReply{"acct-a", cancel})
	r.svc.busy.Store(b, activeReply{"acct-b", other})
	status, _ := r.as(t, "acct-a", "g-a", "DELETE", "/v1/chat/consent", nil)
	if status != 200 || first.Err() == nil || second.Err() != nil {
		t.Fatal(status, first.Err(), second.Err())
	}
}

func TestAdaptiveRouting(t *testing.T) {
	fast := &scriptModel{final: func([]agy.Message) string { return "[ESCALATE]" }}
	deep := &scriptModel{}
	a := Agent{Model: deep, Fast: fast, Verified: func(s string) string {
		if s == "guide" {
			return "verified"
		}
		return ""
	}}
	for _, q := range []string{"guide", "hello", "account error"} {
		if _, err := a.Reply(context.Background(), Scope{}, []Message{{Role: agy.RoleUser, Text: q}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if fast.turn != 1 || deep.turn != 2 {
		t.Fatal(fast.turn, deep.turn)
	}
	h := make([]Message, 25)
	for i := range h {
		h[i] = Message{Role: agy.RoleUser, Text: strings.Repeat("ü", 150)}
	}
	if m := compact(h); len(m) != 9 || m[0].Role != agy.RoleUser || m[8].Content != h[24].Text {
		t.Fatal("compaction")
	}
}
