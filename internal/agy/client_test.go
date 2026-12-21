package agy

import (
	"context"
	"encoding/json"
	"os"
	"pakka/internal/ops"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFakeAgy writes an executable shell script that records argv, stdin, and
// GEMINI_API_KEY to a sidecar file, then prints scriptOut and exits with code.
func writeFakeAgy(t *testing.T, scriptOut string, exitCode int) (bin, recordPath string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "agy")
	recordPath = filepath.Join(dir, "record.txt")
	body := "#!/bin/sh\n" +
		"{\n" +
		"  printf 'ARGS: %s\\n' \"$*\"\n" +
		"  printf 'GEMINI_API_KEY=%s\\n' \"$GEMINI_API_KEY\"\n" +
		"  echo ENV=$PAKKA_DATABASE_URL:$PAKKA_DISCORD_TOKEN:$AGY_ADC_AUTH\n" +
		"  printf 'STDIN: '\n" +
		"  cat\n" +
		"} > " + quoteSH(recordPath) + "\n" +
		"cat <<'EOF'\n" + scriptOut + "\nEOF\n" +
		"exit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, recordPath
}

func quoteSH(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestChatPlainTextAndSecurityFlags(t *testing.T) {
	out := `{"event":"init","conversation_id":"c1"}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"All systems green.\n"}}`
	bin, rec := writeFakeAgy(t, out, 0)

	c := NewClient(Options{
		Bin:          bin,
		Model:        "gemini-4-hydrogen-low",
		Effort:       "low",
		GeminiAPIKey: "secret-key",
		WorkDir:      t.TempDir(),
		Timeout:      10 * time.Second,
	})
	msg, err := c.Chat(context.Background(), []Message{
		{Role: RoleSystem, Content: "Be brief."},
		{Role: RoleUser, Content: "Status?"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Role != RoleAssistant || msg.Content != "All systems green." {
		t.Fatalf("got %+v", msg)
	}
	raw, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"--input-format stream-json",
		"--output-format stream-json",
		"--disable-slash-commands",
		"--model gemini-4-hydrogen-low",
		"--effort low",
		`"toolPermission":"strict"`,
		`"command(*)"`,
		`"modelProvider":"gemini"`,
		"GEMINI_API_KEY=secret-key",
		"Status?",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in invocation record:\n%s", want, got)
		}
	}
}

func TestChatToolCallsStructuredOutput(t *testing.T) {
	out := `{"event":"result","result":{"status":"SUCCESS","response":"ignored dup","structured_output":{"content":"","tool_calls":[{"name":"service_status","arguments":"{}"},{"name":"recent_alerts","arguments":{"n":5}}]}}}`
	bin, rec := writeFakeAgy(t, out, 0)

	c := NewClient(Options{Bin: bin})
	msg, err := c.Chat(context.Background(), []Message{
		{Role: RoleUser, Content: "Check status"},
	}, []Tool{
		{Type: "function", Function: FunctionDef{Name: "service_status", Description: "Status"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v", msg.ToolCalls)
	}
	if msg.ToolCalls[0].ID != "call-1" || msg.ToolCalls[0].Function.Name != "service_status" || msg.ToolCalls[0].Function.Arguments != "{}" {
		t.Errorf("tc[0] = %+v", msg.ToolCalls[0])
	}
	if msg.ToolCalls[1].ID != "call-2" || msg.ToolCalls[1].Function.Name != "recent_alerts" || msg.ToolCalls[1].Function.Arguments != `{"n":5}` {
		t.Errorf("tc[1] = %+v", msg.ToolCalls[1])
	}
	raw, _ := os.ReadFile(rec)
	if !strings.Contains(string(raw), "--json-schema") || !strings.Contains(string(raw), "service_status") {
		t.Errorf("expected --json-schema and tool list in record:\n%s", string(raw))
	}
}

func TestChatJSON(t *testing.T) {
	out := `{"event":"result","result":{"status":"SUCCESS","structured_output":{"flag":true,"severity":"high","reason":"harassment"}}}`
	bin, _ := writeFakeAgy(t, out, 0)
	c := NewClient(Options{Bin: bin})
	var got struct {
		Flag     bool   `json:"flag"`
		Severity string `json:"severity"`
		Reason   string `json:"reason"`
	}
	err := c.ChatJSON(context.Background(), []Message{{Role: RoleUser, Content: "check"}}, map[string]any{"type": "object"}, &got)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Flag || got.Severity != "high" || got.Reason != "harassment" {
		t.Fatalf("got %+v", got)
	}
}

func TestChatErrorStatus(t *testing.T) {
	out := `{"event":"result","result":{"status":"ERROR","error":"authentication required"}}`
	bin, _ := writeFakeAgy(t, out, 1)
	c := NewClient(Options{Bin: bin})
	_, err := c.Chat(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "authentication required") {
		t.Fatalf("got err = %v", err)
	}
}

func TestWithModelAndEqualProfile(t *testing.T) {
	base := NewClient(Options{Bin: "agy", Model: "gemini-4-carbon-medium"})
	fast := base.WithModel("gemini-4-hydrogen-low", "low")
	strong := base.WithModel("gemini-4-neon-high", "high")
	if base.EqualProfile(fast) || fast.EqualProfile(strong) {
		t.Fatalf("profiles should differ: %s / %s / %s", base.ModelName(), fast.ModelName(), strong.ModelName())
	}
	same := fast.WithModel("", "")
	if !fast.EqualProfile(same) {
		t.Fatalf("expected equal profile: %s vs %s", fast.ModelName(), same.ModelName())
	}
	if def := NewClient(Options{}).ModelName(); def != "default" {
		t.Fatalf("default ModelName = %q", def)
	}
}

func TestChildEnvironment(t *testing.T) {
	t.Setenv("PAKKA_DATABASE_URL", "synthetic")
	t.Setenv("PAKKA_DISCORD_TOKEN", "synthetic")
	t.Setenv("GEMINI_API_KEY", "synthetic")
	t.Setenv("AGY_ADC_AUTH", "true")
	for _, key := range []string{"", "explicit"} {
		bin, rec := writeFakeAgy(t, `{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`, 0)
		_, err := NewClient(Options{Bin: bin, GeminiAPIKey: key}).Chat(context.Background(), []Message{{Role: RoleUser, Content: "hi"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(rec)
		if err != nil || !strings.Contains(string(data), "ENV=::true\n") || !strings.Contains(string(data), "GEMINI_API_KEY="+key+"\n") {
			t.Fatal("incorrect CLI environment", err)
		}
	}
}

func TestSessionIsolationAndCleanup(t *testing.T) {
	parent := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", parent)
	t.Setenv("TMPDIR", root)
	t.Setenv("AGY_ADC_AUTH", "")
	login := filepath.Join(parent, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(login, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"antigravity-oauth-token-unified", "cli.log"} {
		if err := os.WriteFile(filepath.Join(login, name), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"success", "failure", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			bin := filepath.Join(parent, "agy")
			marker := filepath.Join(parent, "checked-"+mode)
			body := `#!/bin/sh
set -eu
test "$TMPDIR" = "$HOME"
test "$XDG_CACHE_HOME" = "$HOME/cache"
test "$XDG_CONFIG_HOME" = "$HOME/config"
test -f "$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified"
test ! -e "$HOME/.gemini/antigravity-cli/cli.log"
echo private > "$HOME/.gemini/antigravity-cli/cli.log"
echo ok > ` + quoteSH(marker) + "\n"
			timeout := 5 * time.Second
			switch mode {
			case "success":
				body += `echo '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}'`
			case "failure":
				body += "exit 1"
			case "timeout":
				body += "exec sleep 10"
				timeout = time.Second
			}
			if err := os.WriteFile(bin, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			_, err := NewClient(Options{Bin: bin, Timeout: timeout}).Chat(context.Background(), []Message{{Role: RoleUser, Content: "hello"}}, nil)
			if (err == nil) != (mode == "success") {
				t.Fatalf("unexpected result %v", err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal(err)
			}
			if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
				t.Fatalf("residual session: %v %v", files, err)
			}
			if data, err := os.ReadFile(filepath.Join(login, "cli.log")); err != nil || string(data) != "synthetic" {
				t.Fatal("persistent history changed")
			}
		})
	}
}

func TestLoginRefreshSurvivesNewClient(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("HOME", parent)
	t.Setenv("AGY_ADC_AUTH", "")
	dir := filepath.Join(parent, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "antigravity-oauth-token-unified")
	if err := os.WriteFile(token, []byte(expiredLogin), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(parent, "fake-agy")
	script := `#!/bin/sh
set -eu
file="$HOME/.gemini/antigravity-cli/antigravity-oauth-token-unified"
case "$(cat "$file")" in
 *expired*) printf '%s' '` + renewedLogin + `' > "$file.new"; mv "$file.new" "$file"; result=refresh;;
 *renewed*) result=reuse;;
 *) exit 1;;
esac
printf '{"event":"result","result":{"status":"SUCCESS","response":"%s"}}\n' "$result"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"refresh", "reuse"} {
		got, err := NewClient(Options{Bin: bin}).Chat(context.Background(), []Message{{Role: RoleUser, Content: "test"}}, nil)
		if err != nil || got.Content != want {
			t.Fatalf("%v %v", got, err)
		}
	}
}

const expiredLogin = `{"token":{"access_token":"expired","refresh_token":"fake","expiry":"2000-01-01T00:00:00Z"},"id_token_email":"user@example.org"}`
const renewedLogin = `{"token":{"access_token":"renewed","refresh_token":"fake","expiry":"2099-01-01T00:00:00Z"},"id_token_email":"user@example.org"}`

func TestRefreshDoesNotReplaceNewLogin(t *testing.T) {
	dir := t.TempDir()
	l := loginSnapshot{source: filepath.Join(dir, "login"), local: filepath.Join(dir, "session"), original: []byte(expiredLogin)}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(l.source, expiredLogin)
	for _, bad := range []string{"broken", strings.Replace(renewedLogin, "user@", "other@", 1), strings.Replace(renewedLogin, "2099", "1999", 1)} {
		write(l.local, bad)
		if l.persist() == nil {
			t.Error("accepted invalid token")
		}
	}
	write(l.source, "new login")
	write(l.local, renewedLogin)
	if err := l.persist(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(l.source); err != nil || string(data) != "new login" {
		t.Fatal("overwrote newer login")
	}
}

func TestModelUsage(t *testing.T) {
	bin, _ := writeFakeAgy(t, `{"event":"result","result":{"status":"SUCCESS","response":"ok","usage":{"input_tokens":31,"output_tokens":5}}}`, 0)
	m := ops.New(2, nil)
	c := NewClient(Options{Bin: bin, Monitor: m, Model: "test"}).For("Chat", false)
	if _, err := c.Chat(context.Background(), []Message{{Role: RoleUser, Content: "hello"}}, nil); err != nil {
		t.Fatal(err)
	}
	c.Escalated()
	u := m.Usage()[c.key()]
	if u.Calls != 1 || u.EstimatedTokens == 0 || u.ReportedCalls != 1 || u.ReportedTokens != 36 || u.Escalations != 1 {
		t.Fatal(u)
	}
}
