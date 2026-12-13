package discord

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/agy"
	"pakka/internal/config"
	"pakka/internal/diagnostics"
	"pakka/internal/investigate"
)

type fakeTriageModel struct {
	mu      sync.Mutex
	calls   int
	replies []agy.Message
	prompts []string
	tools   [][]agy.Tool
}

func (f *fakeTriageModel) Complete(_ context.Context, msgs []agy.Message, tools []agy.Tool) (agy.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := f.calls
	f.calls++
	if len(msgs) > 1 {
		f.prompts = append(f.prompts, msgs[len(msgs)-1].Content)
	}
	f.tools = append(f.tools, tools)
	if idx < len(f.replies) {
		return f.replies[idx], nil
	}
	return agy.Message{Role: agy.RoleAssistant, Content: `{"action":"ignore","valid":false,"reply":"","staff_summary":""}`}, nil
}

type fakeDocsSearcher struct {
	mu      sync.Mutex
	queries []string
	result  string
}

func (d *fakeDocsSearcher) Search(_ context.Context, query string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queries = append(d.queries, query)
	return d.result
}

type recordedReply struct {
	channelID  string
	guildID    string
	replyTo    string
	messageID  string
	content    string
	components []discordgo.MessageComponent
}

type fakeTriageReplier struct {
	mu      sync.Mutex
	replies []recordedReply
	staff   []recordedReply
	updates []recordedReply
}

func (r *fakeTriageReplier) Reply(channelID, guildID, replyToMessageID, content string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = append(r.replies, recordedReply{
		channelID: channelID,
		guildID:   guildID,
		replyTo:   replyToMessageID,
		content:   content,
	})
	return nil
}

func (r *fakeTriageReplier) PostStaff(channelID, content string, components []discordgo.MessageComponent) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := "staff-msg-" + string(rune('1'+len(r.staff)))
	r.staff = append(r.staff, recordedReply{
		channelID:  channelID,
		messageID:  id,
		content:    content,
		components: components,
	})
	return id, nil
}

func (r *fakeTriageReplier) UpdateStaff(channelID, messageID, content string, components []discordgo.MessageComponent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updates = append(r.updates, recordedReply{
		channelID:  channelID,
		messageID:  messageID,
		content:    content,
		components: components,
	})
	return nil
}

type triageProber struct{}

func (triageProber) Probe(_ context.Context, _ Target) (bool, string) { return true, "200 OK" }

func TestTriageMonitorValidHelpWithDocsAndStatus(t *testing.T) {
	docs := &fakeDocsSearcher{
		result: "Found: Harbor Switch Setup (https://docs.openpak.org/switch/harbor/) — press F7 to detach Joy-Con.",
	}
	mon := NewMonitor([]Target{{Name: "Core/accounts", URL: "https://example.invalid"}}, time.Minute,
		triageProber{}, nil, "", slog.Default())
	mon.RunOnce(context.Background())

	model := &fakeTriageModel{
		replies: []agy.Message{
			{
				Role: agy.RoleAssistant,
				ToolCalls: []agy.ToolCall{
					{ID: "tc1", Function: agy.FunctionCall{Name: "docs_search", Arguments: `{"query":"harbor joy-con setup"}`}},
					{ID: "tc2", Function: agy.FunctionCall{Name: "service_status", Arguments: `{}`}},
				},
			},
			{
				Role:    agy.RoleAssistant,
				Content: `{"action":"valid_help","valid":true,"reply":"Press F7 in Harbor to detach Joy-Con during setup (see https://docs.openpak.org/switch/harbor/). Core services are up.","staff_summary":""}`,
			},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:       model,
		ModelLabel:  "gemini-4-neon-medium",
		HelpChannel: "help-ch",
		BugChannel:  "bug-ch",
		Docs:        docs,
		Monitor:     mon,
		Replier:     rep,
		Cooldown:    time.Minute,
	})

	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:   "u1",
		AuthorName: "alice",
		GuildID:    "g1",
		ChannelID:  "help-ch",
		MessageID:  "m100",
		Content:    "Harbor v0.3.17 asks me to detach joy-con on Windows setup, how do I do that?",
	})
	if !replied || out.Action != "valid_help" || !out.Valid {
		t.Fatalf("unexpected outcome: %+v replied=%v", out, replied)
	}
	if len(docs.queries) != 1 || docs.queries[0] != "harbor joy-con setup" {
		t.Fatalf("expected docs_search tool call, got %v", docs.queries)
	}
	if len(rep.replies) != 1 || rep.replies[0].replyTo != "m100" || rep.replies[0].channelID != "help-ch" {
		t.Fatalf("expected inline Discord reply to m100, got %+v", rep.replies)
	}
	if len(rep.staff) != 0 {
		t.Fatalf("help reply should not post staff alert, got %+v", rep.staff)
	}

	// Second message within cooldown is suppressed.
	_, replied2 := tm.Process(context.Background(), Incoming{
		AuthorID:  "u1",
		GuildID:   "g1",
		ChannelID: "help-ch",
		MessageID: "m101",
		Content:   "Still wondering about Joy-Con controls on Harbor?",
	})
	if replied2 {
		t.Fatal("expected cooldown to suppress immediate follow-up after valid_help")
	}
}

func TestTriageMonitorValidBugMirrorsToStaffAlerts(t *testing.T) {
	model := &fakeTriageModel{
		replies: []agy.Message{
			{
				Role: agy.RoleAssistant,
				Content: "```json\n" +
					`{"action":"valid_bug","valid":true,"reply":"Thanks for the detailed report! We have flagged this for the team.","staff_summary":"Harbor v0.3.17 crashes on macOS when opening eShop with error 2124-4007"}` +
					"\n```",
			},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:         model,
		HelpChannel:   "help-ch",
		BugChannel:    "bug-ch",
		AlertsChannel: "alerts-ch",
		Replier:       rep,
		Cooldown:      time.Minute,
	})

	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:   "u2",
		AuthorName: "bob",
		GuildID:    "g1",
		ChannelID:  "bug-ch",
		MessageID:  "m200",
		Content:    "Harbor v0.3.17 on macOS arm64 crashes when opening eShop (steps: boot HOME -> eShop -> error 2124-4007).",
		Attachments: []AttachmentInfo{
			{Filename: "eden_log.txt", ContentType: "text/plain", Size: 2048},
		},
	})
	if !replied || out.Action != "valid_bug" || !out.Valid {
		t.Fatalf("unexpected bug outcome: %+v replied=%v", out, replied)
	}
	if len(model.prompts) == 0 || !strings.Contains(model.prompts[0], "eden_log.txt") {
		t.Fatalf("expected attachment metadata in prompt, got %v", model.prompts)
	}
	if len(rep.replies) != 1 || rep.replies[0].replyTo != "m200" {
		t.Fatalf("expected reply to m200, got %+v", rep.replies)
	}
	if len(rep.staff) != 1 || rep.staff[0].channelID != "alerts-ch" {
		t.Fatalf("expected staff alert mirror, got %+v", rep.staff)
	}
	if !strings.Contains(rep.staff[0].content, "https://discord.com/channels/g1/bug-ch/m200") {
		t.Fatalf("expected Discord jump link in staff mirror, got %q", rep.staff[0].content)
	}
}

func TestTriageMonitorIgnoreAndInvalidAndWrongChannel(t *testing.T) {
	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"ignore","valid":false,"reply":"","staff_summary":""}`},
			{Role: agy.RoleAssistant, Content: `{"action":"invalid","valid":false,"reply":"Ryujinx is retired on OpenPak; please switch to Harbor (https://docs.openpak.org).","staff_summary":""}`},
			{Role: agy.RoleAssistant, Content: `{"action":"wrong_channel","valid":false,"reply":"That looks like a bug report — please post it in <#bug-ch> with repro steps.","staff_summary":""}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:       model,
		HelpChannel: "help-ch",
		BugChannel:  "bug-ch",
		Replier:     rep,
		Cooldown:    time.Minute,
	})

	// 1. Ignore stays silent and does not consume cooldown.
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID: "u3", GuildID: "g1", ChannelID: "help-ch", MessageID: "m1",
		Content: "thanks everyone, got it working!",
	})
	if replied || out.Action != "ignore" {
		t.Fatalf("expected ignore/silent, got %+v replied=%v", out, replied)
	}

	// 2. Same user posts an invalid emulator report immediately after ignore -> should still be processed!
	out, replied = tm.Process(context.Background(), Incoming{
		AuthorID: "u3", GuildID: "g1", ChannelID: "bug-ch", MessageID: "m2",
		Content: "Ryujinx won't connect to OpenPak Switch servers",
	})
	if !replied || out.Action != "invalid" || out.Valid {
		t.Fatalf("expected invalid reply, got %+v replied=%v", out, replied)
	}

	// 3. Different user posts wrong_channel in #help.
	out, replied = tm.Process(context.Background(), Incoming{
		AuthorID: "u4", GuildID: "g1", ChannelID: "help-ch", MessageID: "m3",
		Content: "Found a crash in nx-baas when uploading mii icon, repro steps attached",
	})
	if !replied || out.Action != "wrong_channel" {
		t.Fatalf("expected wrong_channel reply, got %+v replied=%v", out, replied)
	}
	if len(rep.replies) != 2 {
		t.Fatalf("expected 2 total replies, got %d", len(rep.replies))
	}
}

func TestTriageMonitorNeedsInfoUsesShortCooldown(t *testing.T) {
	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"needs_info","valid":false,"reply":"Could you share your platform, Harbor version, and error code?","staff_summary":""}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:       model,
		HelpChannel: "help-ch",
		Replier:     rep,
		Cooldown:    5 * time.Minute,
	})
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID: "u5", GuildID: "g1", ChannelID: "help-ch", MessageID: "m5",
		Content: "My game won't connect to OpenPak",
	})
	if !replied || out.Action != "needs_info" {
		t.Fatalf("unexpected outcome: %+v replied=%v", out, replied)
	}
	tm.mu.Lock()
	until := tm.lastUntil["u5/help-ch"]
	tm.mu.Unlock()
	if rem := time.Until(until); rem > needsInfoTriageCooldown+time.Second {
		t.Fatalf("expected short needs_info cooldown <= %s, got %s", needsInfoTriageCooldown, rem)
	}
}

func TestTriageMonitorFinalStepForcesAnswerWithoutTools(t *testing.T) {
	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, ToolCalls: []agy.ToolCall{{ID: "1", Function: agy.FunctionCall{Name: "docs_search", Arguments: `{"query":"dns"}`}}}},
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"Set your DNS per the docs.","staff_summary":""}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:       model,
		HelpChannel: "help-ch",
		Docs:        &fakeDocsSearcher{result: "DNS guide"},
		Replier:     rep,
		Steps:       2,
	})
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID: "u6", GuildID: "g1", ChannelID: "help-ch", MessageID: "m6",
		Content: "What DNS address should I enter on my Switch?",
	})
	if !replied || out.Action != "valid_help" {
		t.Fatalf("expected final answer on step 2, got %+v replied=%v", out, replied)
	}
	if len(model.tools) != 2 || len(model.tools[0]) == 0 || len(model.tools[1]) != 0 {
		t.Fatalf("expected tools on step 0 and nil tools on final step, got %d / %d", len(model.tools[0]), len(model.tools[1]))
	}
}

func TestParseTriageOutcomeWithProse(t *testing.T) {
	raw := "Sure, here is the JSON:\n{\"action\":\"valid_help\",\"valid\":true,\"reply\":\"Check docs.\",\"staff_summary\":\"\"}\nThanks."
	got, err := parseTriageOutcome(raw)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.Action != "valid_help" || !got.Valid || got.Reply != "Check docs." {
		t.Fatalf("unexpected parsed outcome: %+v", got)
	}
}

func TestBotRoutesWatchedHelpAndBugToTriageWithoutDoubleReply(t *testing.T) {
	cfg := config.Load()
	cfg.DiscordPrefix = "!pakka"
	cfg.SupportSetupChannel = "help-ch"
	cfg.SupportBugChannel = "bug-ch"

	runner := diagnostics.NewRunner(cfg)
	inv := investigate.NewInvestigator(cfg)
	bot := &Bot{
		runner:       runner,
		investigator: inv,
		prefix:       "!pakka",
		router:       NewRouterFromConfig(cfg, nil),
		faq:          NewFAQ("lfg-ch", time.Minute, slog.Default()),
		log:          slog.Default(),
	}

	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"Triaged by Neon.","staff_summary":""}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:       model,
		HelpChannel: "help-ch",
		BugChannel:  "bug-ch",
		Replier:     rep,
	})
	bot.SetTriage(tm)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tm.Run(ctx)

	sender := &fakeSender{}
	// Plain question in #help goes to Neon triage, NOT router/faq!
	bot.Handle(ctx, sender, Incoming{
		AuthorID:  "u10",
		GuildID:   "g1",
		ChannelID: "help-ch",
		MessageID: "m10",
		Content:   "I found a bug crash in Harbor when launching Switch HOME menu",
	})
	if len(sender.posts) != 0 {
		t.Fatalf("expected router/faq to stay quiet when triage is active, got %v", sender.posts)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rep.mu.Lock()
		n := len(rep.replies)
		rep.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if len(rep.replies) != 1 || rep.replies[0].content != "Triaged by Neon." {
		b, _ := json.Marshal(rep.replies)
		t.Fatalf("expected 1 triage reply, got %s", b)
	}

	// Prefixed !pakka command in #help still runs normally!
	bot.Handle(ctx, sender, Incoming{
		AuthorID:  "u10",
		GuildID:   "g1",
		ChannelID: "help-ch",
		MessageID: "m11",
		Content:   "!pakka",
	})
	if len(sender.posts) != 1 {
		t.Fatalf("expected !pakka command to still work in #help, got %d replies", len(sender.posts))
	}
}

func TestTriageStaffButtonOpensSignedT3WebhookAndUpdatesCard(t *testing.T) {
	const secret = "test-hmac-secret-123"
	var gotSig string
	var gotBody []byte
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotSig = r.Header.Get("X-Pakka-Signature")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	model := &fakeTriageModel{
		replies: []agy.Message{
			{
				Role:    agy.RoleAssistant,
				Content: `{"action":"valid_bug","valid":true,"reply":"Confirmed bug — flagged for staff.","staff_summary":"Harbor crashes on eShop boot"}`,
			},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:         model,
		HelpChannel:   "help-ch",
		BugChannel:    "bug-ch",
		AlertsChannel: "alerts-ch",
		Replier:       rep,
		T3:            NewWebhookT3Trigger(srv.URL, secret),
	})
	bot := &Bot{
		modRoles: map[string]bool{"mod-role": true},
		log:      slog.Default(),
	}
	bot.SetTriage(tm)

	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:   "u20",
		AuthorName: "player1",
		GuildID:    "g1",
		ChannelID:  "bug-ch",
		MessageID:  "m500",
		Content:    "Harbor v0.3.17 crashes when launching eShop on Windows x64",
	})
	if !replied || out.Action != "valid_bug" {
		t.Fatalf("unexpected triage outcome: %+v replied=%v", out, replied)
	}
	if len(rep.staff) != 1 || len(rep.staff[0].components) != 1 {
		t.Fatalf("expected 1 staff alert card with action row, got %+v", rep.staff)
	}
	row := rep.staff[0].components[0].(discordgo.ActionsRow)
	openBtn := row.Components[0].(discordgo.Button)
	if !strings.HasPrefix(openBtn.CustomID, "pakka:triage:t3:bug-") {
		t.Fatalf("unexpected open button custom id: %q", openBtn.CustomID)
	}

	// Non-mod click is rejected.
	denied := bot.HandleTriageButton(context.Background(), "g1", "random-user", nil, openBtn.CustomID)
	if !strings.Contains(denied, "Only moderators") || calls != 0 {
		t.Fatalf("expected non-mod rejection, got %q calls=%d", denied, calls)
	}

	// Mod click fires the signed T3 webhook and updates the card in place.
	okMsg := bot.HandleTriageButton(context.Background(), "g1", "staff-1", []string{"mod-role"}, openBtn.CustomID)
	if !strings.Contains(okMsg, "Opened a new T3 Code thread") || calls != 1 {
		t.Fatalf("expected T3 webhook call, got %q calls=%d", okMsg, calls)
	}

	// Verify HMAC-SHA256 signature and payload fields.
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature mismatch: got %q want %q", gotSig, wantSig)
	}
	var payload map[string]any
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("invalid webhook json: %v", err)
	}
	if payload["event"] != "bug_report_approved" || payload["approved_by"] != "staff-1" || payload["staff_summary"] != "Harbor crashes on eShop boot" {
		t.Fatalf("unexpected webhook payload: %+v", payload)
	}

	// Staff card updated and buttons removed.
	if len(rep.updates) != 1 || !strings.Contains(rep.updates[0].content, "opened by <@staff-1>") || len(rep.updates[0].components) != 0 {
		t.Fatalf("expected staff card updated without buttons, got %+v", rep.updates)
	}

	// Second click is rejected as already opened (no duplicate webhook call).
	dup := bot.HandleTriageButton(context.Background(), "g1", "staff-1", []string{"mod-role"}, openBtn.CustomID)
	if !strings.Contains(dup, "already `opened`") || calls != 1 {
		t.Fatalf("expected duplicate click guard, got %q calls=%d", dup, calls)
	}
}

func TestTriageStaffDismissButton(t *testing.T) {
	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"valid_bug","valid":true,"reply":"Flagged.","staff_summary":"Minor UI glitch"}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:         model,
		BugChannel:    "bug-ch",
		AlertsChannel: "alerts-ch",
		Replier:       rep,
		T3:            NewWebhookT3Trigger("https://example.invalid/hook", "sec"),
	})
	bot := &Bot{
		modRoles: map[string]bool{"mod-role": true},
		log:      slog.Default(),
	}
	bot.SetTriage(tm)

	tm.Process(context.Background(), Incoming{
		AuthorID:  "u21",
		GuildID:   "g1",
		ChannelID: "bug-ch",
		MessageID: "m501",
		Content:   "Small visual overlap in account settings page on mobile",
	})
	row := rep.staff[0].components[0].(discordgo.ActionsRow)
	dismissBtn := row.Components[1].(discordgo.Button)
	msg := bot.HandleTriageButton(context.Background(), "g1", "staff-2", []string{"mod-role"}, dismissBtn.CustomID)
	if !strings.Contains(msg, "Dismissed") {
		t.Fatalf("expected dismiss confirmation, got %q", msg)
	}
	if len(rep.updates) != 1 || !strings.Contains(rep.updates[0].content, "Dismissed** by <@staff-2>") {
		t.Fatalf("expected dismissed card update, got %+v", rep.updates)
	}
}
