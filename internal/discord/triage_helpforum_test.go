// SPDX-License-Identifier: AGPL-3.0-only

package discord

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"pakka/internal/agy"
	"pakka/internal/helpforum"
)

type memHelpForumBackend struct {
	mu       sync.Mutex
	channels []string
	entries  map[string]map[string]helpforum.RemoteEntry
	nextID   int64
}

func newMemHelpForumBackend() *memHelpForumBackend {
	var chans []string
	for _, l := range helpforum.Languages {
		chans = append(chans, l.HelpChannel)
	}
	return &memHelpForumBackend{
		channels: chans,
		entries:  map[string]map[string]helpforum.RemoteEntry{},
		nextID:   500,
	}
}

func (m *memHelpForumBackend) List(_ context.Context, channel string, _ int) (helpforum.ListResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []helpforum.RemoteEntry
	for _, byCh := range m.entries {
		for ch, e := range byCh {
			if channel != "" && ch != channel {
				continue
			}
			list = append(list, e)
		}
	}
	return helpforum.ListResponse{Channels: append([]string(nil), m.channels...), Entries: list}, nil
}

func (m *memHelpForumBackend) Upsert(_ context.Context, req helpforum.UpsertRequest) (helpforum.UpsertResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[req.Key] == nil {
		m.entries[req.Key] = map[string]helpforum.RemoteEntry{}
	}
	if cur, ok := m.entries[req.Key][req.Channel]; ok {
		cur.Body = req.Body
		cur.Pinned = req.Pin
		m.entries[req.Key][req.Channel] = cur
		return helpforum.UpsertResponse{ID: cur.ID, Channel: req.Channel, Key: req.Key, Created: false}, nil
	}
	m.nextID++
	e := helpforum.RemoteEntry{
		ID:       m.nextID,
		Channel:  req.Channel,
		Key:      req.Key,
		Body:     req.Body,
		Pinned:   req.Pin,
		Official: true,
	}
	m.entries[req.Key][req.Channel] = e
	return helpforum.UpsertResponse{ID: e.ID, Channel: req.Channel, Key: req.Key, Created: true}, nil
}

func TestTriageHelpForumZeroTokenFastPath(t *testing.T) {
	backend := newMemHelpForumBackend()
	hf, err := helpforum.New(helpforum.Options{Backend: backend, AutoAdd: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hf.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	model := &fakeTriageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"Custom Neon follow-up troubleshooting answer."}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:        model,
		HelpChannel:  "help-en",
		HelpChannels: []string{"ajuda-pt=pt"},
		BugChannel:   "bugs-1",
		HelpForum:    hf,
		Replier:      rep,
		Cooldown:     time.Minute,
	})

	// 1. Known error code in Portuguese #ajuda -> instant zero-token reply!
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:  "u1",
		GuildID:   "g1",
		ChannelID: "ajuda-pt",
		MessageID: "m1",
		Content:   "Estou tendo o erro 2123-0011 no Switch quando tento vincular minha conta",
	})
	if !replied || out.Action != "valid_help" {
		t.Fatalf("expected fast-path reply, got replied=%v out=%+v", replied, out)
	}
	if model.calls != 0 {
		t.Fatalf("expected 0 LLM calls on zero-token fast path, got %d", model.calls)
	}
	if len(rep.replies) != 1 {
		t.Fatalf("expected 1 Discord reply, got %d", len(rep.replies))
	}
	got := rep.replies[0].content
	if !strings.Contains(got, "https://discord.com/channels/1563490410607677582/1584874520487919660") || strings.Contains(got, "openpak://") {
		t.Fatalf("Portuguese reply missing Discord guide: %s", got)
	}

	// 2. Direct reply to Pakka bypasses fast path so Neon handles the follow-up.
	out2, replied2 := tm.Process(context.Background(), Incoming{
		AuthorID:         "u1",
		GuildID:          "g1",
		ChannelID:        "ajuda-pt",
		MessageID:        "m2",
		ReplyToMessageID: "reply-1",
		ReplyToBot:       true,
		Content:          "Still getting 2123-0011 after updating Switch Patcher",
	})
	if !replied2 || out2.Reply != "Custom Neon follow-up troubleshooting answer." {
		t.Fatalf("expected Neon follow-up reply, got replied=%v out=%+v", replied2, out2)
	}
	if model.calls != 1 {
		t.Fatalf("expected 1 LLM call for follow-up, got %d", model.calls)
	}
}

func TestTriagePublishesNewReportedProblemAndReusesFastPath(t *testing.T) {
	backend := newMemHelpForumBackend()
	hf, err := helpforum.New(helpforum.Options{Backend: backend, AutoAdd: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hf.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Neon first uses help_forum_search, then answers + proposes a new forum_entry.
	triageModel := &fakeTriageModel{
		replies: []agy.Message{
			{
				Role: agy.RoleAssistant,
				ToolCalls: []agy.ToolCall{{
					ID: "tc-1",
					Function: agy.FunctionCall{
						Name:      "help_forum_search",
						Arguments: `{"query":"2124-8888","lang":"en"}`,
					},
				}},
			},
			{
				Role: agy.RoleAssistant,
				Content: `{
					"action":"valid_help",
					"valid":true,
					"reply":"Error 2124-8888 happens when your console clock is out of sync. Sync the Switch clock and reboot.",
					"reason":"new reported clock error",
					"forum_entry":{
						"slug":"fix-error-2124-8888-clock",
						"tag":"Switch",
						"title":"Fix Error 2124-8888 (Console Clock Out of Sync)",
						"body":"Sync your Switch date and time via the internet, select OpenPak in Switch Patcher, and reboot.",
						"keywords":["2124-8888","clock"]
					}
				}`,
			},
		},
	}

	trMap := map[string]map[string]string{}
	for _, l := range helpforum.Languages {
		if l.Code == "en" {
			continue
		}
		trMap[l.Code] = map[string]string{
			"title": "[" + l.Code + "] Error 2124-8888",
			"body":  "[" + l.Code + "] Sync clock and reboot.",
		}
	}
	trJSON, _ := json.Marshal(trMap)
	fastTranslator := &fakeTriageModel{
		replies: []agy.Message{{Role: agy.RoleAssistant, Content: string(trJSON)}},
	}

	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:        triageModel,
		FastModel:    fastTranslator,
		HelpChannel:  "help-en",
		HelpChannels: []string{"ayuda-es=es"},
		HelpForum:    hf,
		Replier:      rep,
		Cooldown:     time.Minute,
	})

	// First user reports brand-new error 2124-8888 -> Neon handles it and publishes to all 11 Help forum languages.
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:  "u10",
		GuildID:   "g1",
		ChannelID: "help-en",
		MessageID: "m10",
		Content:   "Getting error 2124-8888 every time I open a game",
	})
	if !replied || out.Action != "valid_help" {
		t.Fatalf("expected triage reply, got %+v", out)
	}
	if !strings.Contains(rep.replies[0].content, helpforum.DiscordVideos) {
		t.Fatalf("expected Discord video forum, got:\n%s", rep.replies[0].content)
	}
	if fastTranslator.calls != 1 {
		t.Fatalf("expected 1 batched translation call on fast model, got %d", fastTranslator.calls)
	}

	// Second user in Spanish #ayuda reports the exact same error 2124-8888 -> ZERO additional LLM calls!
	callsBefore := triageModel.calls
	out2, replied2 := tm.Process(context.Background(), Incoming{
		AuthorID:  "u11",
		GuildID:   "g1",
		ChannelID: "ayuda-es",
		MessageID: "m11",
		Content:   "Me sale el error 2124-8888 al entrar",
	})
	if !replied2 || out2.Action != "valid_help" {
		t.Fatalf("expected zero-token reuse reply, got %+v", out2)
	}
	if triageModel.calls != callsBefore {
		t.Fatalf("expected 0 new triage LLM calls for already-reported problem, got %d", triageModel.calls-callsBefore)
	}
	if !strings.Contains(rep.replies[1].content, helpforum.DiscordVideos) {
		t.Fatalf("expected Spanish Discord video forum link on reuse, got:\n%s", rep.replies[1].content)
	}
}

func TestBotHelpForumStaffCommands(t *testing.T) {
	backend := newMemHelpForumBackend()
	hf, err := helpforum.New(helpforum.Options{Backend: backend, AutoAdd: true})
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{
		prefix:   "!pakka",
		modRoles: map[string]bool{"mod-role": true},
	}
	b.SetHelpForum(hf)

	// Non-staff denied.
	if got := b.cmdHelpForum(context.Background(), Incoming{GuildID: "g1", AuthorID: "u1"}, []string{"status"}); !strings.Contains(got, "staff only") {
		t.Fatalf("expected staff-only rejection, got %q", got)
	}

	staff := Incoming{GuildID: "g1", AuthorID: "m1", Roles: []string{"mod-role"}}
	// Sync command populates all 11 channels x 19 entries.
	syncOut := b.cmdHelpForum(context.Background(), staff, []string{"sync"})
	if !strings.Contains(syncOut, "11` channels") || !strings.Contains(syncOut, "209` created") {
		t.Fatalf("unexpected sync output: %s", syncOut)
	}

	// Status reports synced counts.
	statusOut := b.cmdHelpForum(context.Background(), staff, []string{"status"})
	if !strings.Contains(statusOut, "Catalog problems: `19`") || !strings.Contains(statusOut, "Active channels (11)") {
		t.Fatalf("unexpected status output: %s", statusOut)
	}

	// Add command publishes a new problem across all 11 languages.
	addOut := b.cmdHelpForum(context.Background(), staff, []string{"add", "Switch", "splat3-match-timeout", "|", "Splatoon 3 Match Timeout", "|", "Check status.openpak.org and reboot your Switch."})
	if !strings.Contains(addOut, "reported-splat3-match-timeout") || !strings.Contains(addOut, "11` language channels") {
		t.Fatalf("unexpected add output: %s", addOut)
	}
}

func TestPublicSupportRoutesAndLinks(t *testing.T) {
	b := testBot()
	b.staffGuild = "g1"
	b.ownID = "999"
	b.publicSupport = true
	hf, err := helpforum.New(helpforum.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rep := &fakeTriageReplier{}
	model := &fakeTriageModel{replies: []agy.Message{{Role: agy.RoleAssistant, Content: `{"action":"valid_bug","valid":true,"reply":"We are reviewing this crash.","staff_summary":"Crash with steps"}`}}}
	tm := NewTriageMonitor(TriageOptions{Model: model, HelpChannel: "help", HelpChannels: []string{"ayuda=es", "ajuda=pt"}, BugChannel: "bugs", Replier: rep, HelpForum: hf, AlertsChannel: "alerts"})
	b.SetTriage(tm)
	for _, tc := range []struct{ channel, question, lang string }{
		{"help", "<@999> How do I fix error 2123-0011?", "en"},
		{"ayuda", "Me sale el error 2123-0011 en la consola", "es"},
		{"ajuda", "!pakka help Estou com erro 2123-0011 no Switch", "pt"},
		{"bugs", "The app crashes every time with error 2123-0011", "en"},
	} {
		in := incoming(tc.question)
		in.ChannelID = tc.channel
		in.MessageID = "msg-" + tc.channel
		handle(t, b, in)
		if len(tm.queue) != 1 {
			t.Fatalf("expected queued %s", tc.channel)
		}
		out, sent := tm.Process(context.Background(), <-tm.queue)
		if !sent || !strings.Contains(Redact(out.Reply), helpforum.DiscordVideo("04-fix-2123-0011")) {
			t.Fatalf("%s: %+v", tc.channel, out)
		}
	}
	if model.calls != 1 || len(rep.staff) != 1 || len(rep.replies) != 4 {
		t.Fatalf("calls=%d alerts=%d replies=%d", model.calls, len(rep.staff), len(rep.replies))
	}
	for _, in := range []Incoming{
		{GuildID: "other", ChannelID: "help", Content: "error 2123-0011"},
		{GuildID: "g1", ChannelID: "chat", Content: "<@999> error 2123-0011"},
		{GuildID: "g1", ChannelID: "help", Content: "!pakka mod list"},
		{GuildID: "g1", ChannelID: "help", Content: "error 2123-0011", AuthorBot: true},
		{GuildID: "g1", ChannelID: "help", Content: "error 2123-0011", ReplyToMessageID: "peer", ReplyToAuthorID: "other"},
	} {
		handle(t, b, in)
	}
	if len(tm.queue) != 0 {
		t.Fatal("unrelated traffic entered support")
	}
	in := incoming("I tried the steps already")
	in.ChannelID = "help"
	in.ReplyToAuthorID = b.ownID
	in.ReplyToMessageID = "prev"
	handle(t, b, in)
	if len(tm.queue) != 1 || !(<-tm.queue).ReplyToBot {
		t.Fatal("lost direct follow-up")
	}
}

func TestRetiredDirectionsInHistory(t *testing.T) {
	got := discordGuideReply("We are checking this.\nOpen the Community app at https://openpak.org/downloads\nopenpak://channel/help", "04-fix-2123-0011")
	if got != "We are checking this.\n🎬 "+helpforum.DiscordVideo("04-fix-2123-0011") {
		t.Fatal(got)
	}
}

func TestHelpThreadCommentCannotTriggerGuide(t *testing.T) {
	hf, err := helpforum.New(helpforum.Options{Backend: newMemHelpForumBackend()})
	if err != nil {
		t.Fatal(err)
	}
	model := &fakeTriageModel{replies: []agy.Message{{Content: `{"action":"needs_info","reply":"Which version?"}`}}}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{Model: model, HelpChannel: "help", HelpForum: hf, Replier: rep})
	in := Incoming{ChannelID: "thread", MessageID: "comment", supportParent: "help", AuthorID: "user", Content: "I saw error 2123-0011 when linking my account on Switch"}
	if _, ok := hf.Match(in.Content, "English"); !ok {
		t.Fatal("expected a matching guide")
	}
	if _, sent := tm.Process(context.Background(), in); sent || len(rep.replies) != 0 || model.calls != 0 {
		t.Fatal("interrupted discussion")
	}
	in.DirectMention = true
	in.MessageID = "question"
	if _, sent := tm.Process(context.Background(), in); !sent || model.calls != 1 {
		t.Fatal("mention should receive contextual support")
	}
}
