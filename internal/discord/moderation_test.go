package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/moderation"
)

type fakeModExec struct {
	timeouts []string
	kicks    []string
	bans     []string
	posted   []string
	updated  []string
}

func (f *fakeModExec) Timeout(guildID, userID string, _ time.Time) error {
	f.timeouts = append(f.timeouts, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) Kick(guildID, userID, _ string) error {
	f.kicks = append(f.kicks, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) Ban(guildID, userID, _ string) error {
	f.bans = append(f.bans, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) PostReview(_ string, content string, _ []discordgo.MessageComponent) (string, error) {
	f.posted = append(f.posted, content)
	return "rev-msg-1", nil
}
func (f *fakeModExec) UpdateReview(_, _, content string, _ []discordgo.MessageComponent) error {
	f.updated = append(f.updated, content)
	return nil
}

type staticScreener struct {
	verdict moderation.Assessment
}

func (s staticScreener) ModelName() string { return "fast" }
func (s staticScreener) Screen(_ context.Context, _ moderation.Message, _ []moderation.Message) (moderation.Assessment, error) {
	return s.verdict, nil
}

func TestModerationReviewButtonsAndCommands(t *testing.T) {
	b := testBot()
	b.modRoles["modrole"] = true
	exec := &fakeModExec{}
	b.modExec = exec
	svc := moderation.New(moderation.Options{
		Screener: staticScreener{verdict: moderation.Assessment{
			Flag: true, Severity: moderation.SeverityHigh, Category: "harassment",
			Reason: "Direct abuse.", SuggestedAction: moderation.SuggestSilence,
		}},
		Log: b.log,
	})
	b.SetModeration(svc, "modrev", nil)

	c := svc.Process(context.Background(), moderation.Message{
		Source: "discord", GuildID: "g1", RoomID: "c1", MessageID: "m99", AuthorID: "baduser", Content: "abusive message",
	})
	if c == nil || len(exec.posted) != 1 {
		t.Fatalf("expected review post, c=%+v posted=%d", c, len(exec.posted))
	}

	// Non-mod button click is rejected.
	if got := b.HandleModButton("g1", "pleb", nil, "pakka:mod:silence1h:"+c.ID); !strings.Contains(got, "Only moderators") {
		t.Fatalf("non-mod got %q", got)
	}
	if len(exec.timeouts) != 0 {
		t.Fatal("non-mod triggered timeout")
	}

	// Moderator clicks Silence 1h.
	if got := b.HandleModButton("g1", "mod1", []string{"modrole"}, "pakka:mod:silence1h:"+c.ID); !strings.Contains(got, "silenced") {
		t.Fatalf("mod silence got %q", got)
	}
	if len(exec.timeouts) != 1 || exec.timeouts[0] != "g1/baduser" {
		t.Fatalf("timeouts = %v", exec.timeouts)
	}
	if len(exec.updated) != 1 || !strings.Contains(exec.updated[0], "Resolved:") {
		t.Fatalf("expected updated review message, got %v", exec.updated)
	}

	// Second click cannot double-act.
	if got := b.HandleModButton("g1", "mod1", []string{"modrole"}, "pakka:mod:ban:"+c.ID); !strings.Contains(got, "already") {
		t.Fatalf("double action got %q", got)
	}
	if len(exec.bans) != 0 {
		t.Fatal("resolved case should not ban")
	}

	// Command path: ban another user via !pakka mod ban.
	c2 := svc.Process(context.Background(), moderation.Message{
		Source: "discord", GuildID: "g1", RoomID: "c1", AuthorID: "baduser2", Content: "scam link",
	})
	if c2 == nil {
		t.Fatal("expected second case")
	}
	in := incoming("!pakka mod ban " + c2.ID + " phishing")
	in.Roles = []string{"modrole"}
	posts := handle(t, b, in)
	if len(posts) != 1 || !strings.Contains(posts[0], "second moderator") || len(exec.bans) != 0 {
		t.Fatalf("first vote %v", posts)
	}
	handle(t, b, in)
	if len(exec.bans) != 0 {
		t.Fatal("one moderator approved twice")
	}
	in.AuthorID = "mod2"
	posts = handle(t, b, in)
	if len(posts) != 1 || !strings.Contains(posts[0], "banned") {
		t.Fatalf("mod ban command = %v", posts)
	}
	if len(exec.bans) != 1 || exec.bans[0] != "g1/baduser2" {
		t.Fatalf("bans = %v", exec.bans)
	}
}

func TestShouldMonitorExcludesStaffChannels(t *testing.T) {
	b := testBot()
	b.staff = map[string]string{"modlog": "mod1", "alerts": "al1"}
	svc := moderation.New(moderation.Options{Screener: staticScreener{}, Log: b.log})
	b.SetModeration(svc, "rev1", nil)
	if b.shouldMonitorChannel("rev1") || b.shouldMonitorChannel("mod1") || b.shouldMonitorChannel("al1") {
		t.Fatal("staff/review channel should never be monitored")
	}
	if !b.shouldMonitorChannel("general") {
		t.Fatal("general channel should be monitored")
	}
}

func TestWarningTranslations(t *testing.T) {
	langs := []string{"en", "es", "pt", "fr", "de", "it", "ja", "ko", "zh", "ru", "pl", "nl", "tr"}
	cases := []moderation.Case{
		{ID: "mod-1234", Category: "spam", Reason: "unsafe @everyone", Excerpt: "unsafe"},
		{ID: "mod-5678", Category: "piracy", Reason: "unsafe @everyone", Excerpt: "unsafe"},
		{ID: "mod-9012", Category: "bot_spam", Reason: "unsafe @everyone", Excerpt: "unsafe"},
	}
	notices := []moderation.Notice{
		{Count: 1, Expires: time.Now(), Deleted: true},
		{Count: 2, Expires: time.Now()},
		{Count: 3, Next: 24 * time.Hour, Review: true},
		{Banned: true, Deleted: true},
		{Banned: true, RepeatPiracy: true, Deleted: true},
		{BotSpam: true, BotSpamOffence: 1, Next: 24 * time.Hour, Deleted: true},
		{BotSpam: true, BotSpamOffence: 2, Next: 7 * 24 * time.Hour, Deleted: true},
		{BotSpam: true, BotSpamOffence: 3, Banned: true, Deleted: true},
		{Reversed: true},
		{Reversed: true, BotSpam: true},
		{Reversed: true, Banned: true},
	}
	for _, lang := range langs {
		for _, c := range cases {
			for _, n := range notices {
				text := warningText(lang, c, n)
				if strings.Contains(text, "unsafe") || strings.Contains(text, "%!") || !strings.Contains(text, c.ID) || !strings.Contains(text, "openpak.org/help") || !strings.Contains(text, translations[lang].appeal) {
					t.Fatal(lang, text)
				}
			}
		}
	}
}

func TestModReviewFormattingAndUnbanButton(t *testing.T) {
	autoBanned := moderation.Case{
		ID:              "mod-ban1",
		Status:          moderation.StatusBanned,
		Source:          "discord",
		GuildID:         "g1",
		RoomID:          "c1",
		AuthorID:        "u1",
		Category:        "piracy",
		Severity:        moderation.SeverityHigh,
		Language:        "es",
		Deleted:         true,
		Strike:          true,
		Confirmed:       true,
		SuggestedAction: moderation.SuggestBan,
		ResolvedBy:      "Pakka",
		ResolutionNote:  "Piracy distribution auto-ban (message deleted)",
	}
	card := formatModReview(autoBanned)
	if !strings.Contains(card, "Lang: `es`") || !strings.Contains(card, "Message: deleted automatically") {
		t.Fatalf("missing metadata in review card: %s", card)
	}
	comps := modReviewComponents(autoBanned)
	if len(comps) != 1 {
		t.Fatalf("expected 1 component row, got %d", len(comps))
	}
	row := comps[0].(discordgo.ActionsRow)
	btn := row.Components[0].(discordgo.Button)
	if btn.Label != "Unban / reverse" || btn.CustomID != "pakka:mod:reverse:mod-ban1" {
		t.Fatalf("unexpected reverse button: %+v", btn)
	}

	manualBanned := autoBanned
	manualBanned.Strike = false
	if got := modReviewComponents(manualBanned); len(got) != 0 {
		t.Fatalf("manual ban should have no reverse button, got %+v", got)
	}
}

func TestHandleEditScreensWithoutReRunningCommands(t *testing.T) {
	b := testBot()
	b.modRoles["modrole"] = true
	gotCh := make(chan moderation.Message, 4)
	svc := moderation.New(moderation.Options{
		Screener: captureScreener{ch: gotCh, verdict: moderation.Assessment{}},
		Log:      b.log,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	b.SetModeration(svc, "modrev", nil)

	// Editing a message submits to moderation (preserving attachments and staff role) without running bot commands.
	b.HandleEdit(Incoming{
		SentAt:      time.Now().UTC(),
		AuthorID:    "u1",
		GuildID:     "g1",
		ChannelID:   "c1",
		MessageID:   "m1",
		Content:     "!pakka help",
		Roles:       []string{"modrole"},
		Attachments: []AttachmentInfo{{Filename: "pack.nsp"}},
	})
	select {
	case msg := <-gotCh:
		if !msg.AuthorStaff || len(msg.Attachments) != 1 || msg.Attachments[0] != "pack.nsp" || msg.Content != "!pakka help" {
			t.Fatalf("unexpected edited message: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for edited message screening")
	}

	// Verify SnowflakeTimestamp fallback preserves pre-start timestamp on MessageUpdate.
	preStartID := "1200000000000000000"
	b.onMessageUpdate(nil, &discordgo.MessageUpdate{
		Message: &discordgo.Message{
			ID:        preStartID,
			ChannelID: "c1",
			GuildID:   "g1",
			Author:    &discordgo.User{ID: "u2", Username: "player"},
			Content:   "edited old message",
		},
	})
	select {
	case msg := <-gotCh:
		wantTS, err := discordgo.SnowflakeTimestamp(preStartID)
		if err != nil || !msg.Timestamp.Equal(wantTS.UTC()) || msg.AuthorStaff {
			t.Fatalf("unexpected update timestamp: msg=%+v want=%v err=%v", msg, wantTS, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MessageUpdate screening")
	}
}

type captureScreener struct {
	ch      chan moderation.Message
	verdict moderation.Assessment
}

func (s captureScreener) ModelName() string { return "fast" }
func (s captureScreener) Screen(_ context.Context, msg moderation.Message, _ []moderation.Message) (moderation.Assessment, error) {
	s.ch <- msg
	return s.verdict, nil
}

func TestStaffCaseListIsGuildScoped(t *testing.T) {
	b := testBot()
	b.modRoles["staff"] = true
	svc := moderation.New(moderation.Options{Screener: staticScreener{verdict: moderation.Assessment{Flag: true, Severity: moderation.SeverityHigh, Category: "harassment", Reason: "review"}}, Log: b.log})
	b.mod = svc
	for _, g := range []string{"local", "other"} {
		if svc.Process(context.Background(), moderation.Message{Source: "discord", GuildID: g, RoomID: g, AuthorID: g + "-user", Content: "synthetic moderation input"}) == nil {
			t.Fatal("case missing")
		}
	}
	got := b.cmdMod(Incoming{GuildID: "local", AuthorID: "mod", Roles: []string{"staff"}}, []string{"list"})
	if strings.Contains(got, "other-user") || !strings.Contains(got, "local-user") {
		t.Fatalf("unexpected case list %q", got)
	}
}

type fakeModContextReader struct {
	aroundMsgs      []*discordgo.Message
	aroundErr       error
	beforeMsgs      []*discordgo.Message
	beforeErr       error
	byID            map[string]*discordgo.Message
	aroundCalls     int
	beforeCalls     int
	channelMsgCalls []string
}

func (f *fakeModContextReader) ChannelMessages(_ string, _ int, beforeID, _, aroundID string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	if aroundID != "" {
		f.aroundCalls++
		return f.aroundMsgs, f.aroundErr
	}
	if beforeID != "" {
		f.beforeCalls++
		return f.beforeMsgs, f.beforeErr
	}
	return nil, nil
}

func (f *fakeModContextReader) ChannelMessage(_, messageID string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.channelMsgCalls = append(f.channelMsgCalls, messageID)
	m, ok := f.byID[messageID]
	if !ok {
		return nil, errors.New("not found")
	}
	return m, nil
}

func TestFetchModContextOrderingReplyAndFallback(t *testing.T) {
	b := testBot()
	reader := &fakeModContextReader{
		byID: map[string]*discordgo.Message{
			"900": {ID: "900", ChannelID: "c1", Author: &discordgo.User{ID: "u9", Username: "older"}, Content: "replied parent"},
		},
	}
	b.modCtx = reader

	// Build 25 older messages (1001..1025) including short and bot context, target 1030, and 18 newer messages (1031..1048).
	msgs := []*discordgo.Message{
		{ID: "1030", ChannelID: "c1", Author: &discordgo.User{ID: "u1", Username: "player"}, Content: "me voy a dar un tiro",
			MessageReference: &discordgo.MessageReference{ChannelID: "c1", MessageID: "1024"}},
	}
	for i := 1048; i >= 1031; i-- {
		content := fmt.Sprintf("after-%d", i)
		if i == 1031 {
			content = "xd"
		}
		msgs = append(msgs, &discordgo.Message{
			ID:        fmt.Sprint(i),
			ChannelID: "c1",
			Author:    &discordgo.User{ID: fmt.Sprintf("ua%d", i), Username: "p"},
			Content:   content,
		})
	}
	for i := 1025; i >= 1001; i-- {
		content := fmt.Sprintf("before-%d", i)
		bot := false
		if i == 1024 {
			content = "no"
		}
		if i == 1023 {
			bot = true
		}
		msgs = append(msgs, &discordgo.Message{
			ID:        fmt.Sprint(i),
			ChannelID: "c1",
			Author:    &discordgo.User{ID: fmt.Sprintf("ub%d", i), Username: "p", Bot: bot},
			Content:   content,
		})
	}
	reader.aroundMsgs = msgs

	got, err := b.fetchModContext(context.Background(), moderation.Message{
		Source:    "discord",
		GuildID:   "g1",
		RoomID:    "c1",
		MessageID: "1030",
	})
	if err != nil {
		t.Fatalf("fetchModContext error: %v", err)
	}
	if len(got.Before) != modContextBeforeMax || got.Before[0].MessageID != "1006" || got.Before[len(got.Before)-1].MessageID != "1025" {
		t.Fatalf("unexpected Before slice: len=%d first=%q last=%q", len(got.Before), got.Before[0].MessageID, got.Before[len(got.Before)-1].MessageID)
	}
	if len(got.After) != modContextAfterMax || got.After[0].MessageID != "1031" || got.After[0].Content != "xd" || got.After[len(got.After)-1].MessageID != "1045" {
		t.Fatalf("unexpected After slice: len=%d first=%+v last=%q", len(got.After), got.After[0], got.After[len(got.After)-1].MessageID)
	}
	if got.RepliedTo == nil || got.RepliedTo.MessageID != "1024" || got.RepliedTo.Content != "no" {
		t.Fatalf("unexpected in-window RepliedTo: %+v", got.RepliedTo)
	}
	if len(reader.channelMsgCalls) != 0 {
		t.Fatalf("unexpected ChannelMessage calls when reply already in Before: %v", reader.channelMsgCalls)
	}
	var sawBot bool
	for _, m := range append(append([]moderation.Message{}, got.Before...), got.After...) {
		if m.MessageID == "1030" {
			t.Fatal("target message was not excluded")
		}
		if m.MessageID == "1023" {
			sawBot = true
		}
	}
	if !sawBot {
		t.Fatal("expected bot context message 1023 to be preserved")
	}

	// Out-of-window reply resolves via ChannelMessage.
	gotOld, err := b.fetchModContext(context.Background(), moderation.Message{
		Source:           "discord",
		GuildID:          "g1",
		RoomID:           "c1",
		MessageID:        "1030",
		ReplyToMessageID: "900",
	})
	if err != nil || gotOld.RepliedTo == nil || gotOld.RepliedTo.MessageID != "900" || gotOld.RepliedTo.Content != "replied parent" {
		t.Fatalf("out-of-window reply = %+v err=%v", gotOld.RepliedTo, err)
	}
	if len(reader.channelMsgCalls) != 1 || reader.channelMsgCalls[0] != "900" {
		t.Fatalf("channelMsgCalls = %v", reader.channelMsgCalls)
	}

	// Cross-channel MessageReference must be ignored without ChannelMessage lookup.
	reader.channelMsgCalls = nil
	reader.aroundMsgs = []*discordgo.Message{
		{ID: "1030", ChannelID: "c1", Author: &discordgo.User{ID: "u1"}, Content: "msg",
			MessageReference: &discordgo.MessageReference{ChannelID: "other-ch", MessageID: "900"}},
	}
	gotCross, err := b.fetchModContext(context.Background(), moderation.Message{
		Source:    "discord",
		GuildID:   "g1",
		RoomID:    "c1",
		MessageID: "1030",
	})
	if err != nil || gotCross.RepliedTo != nil || len(reader.channelMsgCalls) != 0 {
		t.Fatalf("cross-channel reply leaked: %+v calls=%v err=%v", gotCross.RepliedTo, reader.channelMsgCalls, err)
	}

	// Error on around falls back to before query.
	reader.aroundErr = errors.New("around failed")
	reader.beforeMsgs = []*discordgo.Message{
		{ID: "1029", ChannelID: "c1", Author: &discordgo.User{ID: "u2"}, Content: "before fallback"},
	}
	gotFallback, err := b.fetchModContext(context.Background(), moderation.Message{
		Source:    "discord",
		GuildID:   "g1",
		RoomID:    "c1",
		MessageID: "1030",
	})
	if err != nil || reader.beforeCalls != 1 || len(gotFallback.Before) != 1 || gotFallback.Before[0].MessageID != "1029" {
		t.Fatalf("before fallback failed: %+v calls=%d err=%v", gotFallback, reader.beforeCalls, err)
	}
}

func TestDiscordMessageEventsPropagateReplyToMessageID(t *testing.T) {
	b := testBot()
	gotCh := make(chan moderation.Message, 4)
	svc := moderation.New(moderation.Options{
		Screener: captureScreener{ch: gotCh, verdict: moderation.Assessment{}},
		Log:      b.log,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	b.SetModeration(svc, "modrev", nil)

	b.onMessage(nil, &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ID:               "2002",
			ChannelID:        "c1",
			GuildID:          "g1",
			Timestamp:        time.Now().UTC(),
			Author:           &discordgo.User{ID: "u1", Username: "player"},
			Content:          "me voy a dar un tiro",
			MessageReference: &discordgo.MessageReference{ChannelID: "c1", MessageID: "2001"},
		},
	})
	select {
	case msg := <-gotCh:
		if msg.ReplyToMessageID != "2001" {
			t.Fatalf("onMessage ReplyToMessageID = %q, want 2001", msg.ReplyToMessageID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onMessage")
	}

	b.onMessageUpdate(nil, &discordgo.MessageUpdate{
		Message: &discordgo.Message{
			ID:               "2003",
			ChannelID:        "c1",
			GuildID:          "g1",
			Timestamp:        time.Now().UTC(),
			Author:           &discordgo.User{ID: "u1", Username: "player"},
			Content:          "edited reply",
			MessageReference: &discordgo.MessageReference{ChannelID: "c1", MessageID: "2001"},
		},
	})
	select {
	case msg := <-gotCh:
		if msg.ReplyToMessageID != "2001" {
			t.Fatalf("onMessageUpdate ReplyToMessageID = %q, want 2001", msg.ReplyToMessageID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onMessageUpdate")
	}
}

func TestBotSpamMetadataAndReverseTimeoutButton(t *testing.T) {
	b := testBot()
	b.ownID = "bot-999"
	tm := NewTriageMonitor(TriageOptions{
		Model:       &fakeTriageModel{},
		HelpChannel: "help-ch",
		BugChannel:  "bug-ch",
	})
	b.SetTriage(tm)

	gotCh := make(chan moderation.Message, 4)
	svc := moderation.New(moderation.Options{
		Screener: captureScreener{ch: gotCh, verdict: moderation.Assessment{}},
		Log:      b.log,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	b.SetModeration(svc, "modrev", nil)

	b.Handle(ctx, &fakeSender{}, Incoming{MessageID: "3001", ChannelID: "help-ch", GuildID: "g1", SentAt: time.Now().UTC(), AuthorID: "u1", AuthorName: "spammer", Content: "<@bot-999> hello again"})
	select {
	case msg := <-gotCh:
		if msg.BotChannelKind != "help" || !msg.TargetsBot {
			t.Fatalf("expected help + TargetsBot, got %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for help mention")
	}

	b.onMessage(nil, &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ID:        "3002",
			ChannelID: "general-ch",
			GuildID:   "g1",
			Timestamp: time.Now().UTC(),
			Author:    &discordgo.User{ID: "u2", Username: "player"},
			Content:   "normal chat message",
		},
	})
	select {
	case msg := <-gotCh:
		if msg.BotChannelKind != "" || msg.TargetsBot {
			t.Fatalf("expected non-bot channel metadata empty, got %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for general message")
	}

	silenced := moderation.Case{
		ID:              "mod-bs1",
		Status:          moderation.StatusSilenced,
		Source:          "discord",
		GuildID:         "g1",
		RoomID:          "help-ch",
		AuthorID:        "u1",
		Category:        "bot_spam",
		Severity:        moderation.SeverityMedium,
		Deleted:         true,
		Strike:          true,
		Confirmed:       true,
		SuggestedAction: moderation.SuggestSilence,
		ResolvedBy:      "Pakka",
		ResolutionNote:  "Bot spam 1-day timeout (offence 1/3)",
	}
	comps := modReviewComponents(silenced)
	if len(comps) != 1 {
		t.Fatalf("expected 1 component row, got %d", len(comps))
	}
	row := comps[0].(discordgo.ActionsRow)
	btn := row.Components[0].(discordgo.Button)
	if btn.Label != "Reverse timeout" || btn.CustomID != "pakka:mod:reverse:mod-bs1" {
		t.Fatalf("unexpected reverse timeout button: %+v", btn)
	}
}

func TestAllChannelModeration(t *testing.T) {
	b := testBot()
	b.modAllChannels = true
	b.staffGuild = "g1"
	b.staff = map[string]string{"logs": "logs"}
	b.tickets = &TicketBridge{forumChannel: "tickets", knownThreads: map[string]int64{"case": 42}}
	ch := make(chan moderation.Message, 12)
	svc := moderation.New(moderation.Options{Screener: captureScreener{ch: ch}, Log: b.log})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go svc.Run(ctx)
	b.SetModeration(svc, "review", nil)
	for _, tc := range []struct {
		room       string
		restricted bool
	}{{"game", false}, {"new-thread", false}, {"review", true}, {"logs", true}, {"tickets", true}, {"case", true}} {
		in := incoming("synthetic message here")
		in.ChannelID = tc.room
		in.SentAt = time.Now()
		handle(t, b, in)
		in.Content = "edited synthetic message"
		b.HandleEdit(in)
		for range 2 {
			select {
			case got := <-ch:
				if got.RoomID != tc.room || got.ReviewOnly != tc.restricted {
					t.Fatalf("wrong scope %+v", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("not screened", tc.room)
			}
		}
	}
}
