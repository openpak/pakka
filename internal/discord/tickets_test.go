package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/agy"
	"pakka/internal/moderation"
	"pakka/internal/tickets"
)

type fakeTicketStore struct {
	mu      sync.Mutex
	nextID  int64
	nextMsg int64
	items   map[int64]tickets.Ticket
	msgs    map[int64][]*tickets.Message
	atts    map[int64]tickets.Upload
	linked  map[string]string // discordID -> accountID
}

func newFakeTicketStore() *fakeTicketStore {
	return &fakeTicketStore{
		items:  map[int64]tickets.Ticket{},
		msgs:   map[int64][]*tickets.Message{},
		atts:   map[int64]tickets.Upload{},
		linked: map[string]string{},
	}
}

func (s *fakeTicketStore) Create(_ context.Context, discordUserID, discordUsername, subject, category, message string, up *tickets.Upload) (tickets.CreateResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.nextMsg++
	acct, linked := s.linked[discordUserID]
	if !linked {
		acct = "discord:" + discordUserID
	}
	now := time.Now()
	t := tickets.Ticket{
		ID:            s.nextID,
		AccountID:     acct,
		DisplayName:   discordUsername,
		Subject:       subject,
		Category:      category,
		Status:        "open",
		DiscordUserID: discordUserID,
		CreatedAt:     now,
		UpdatedAt:     now,
		Messages:      1,
	}
	m := &tickets.Message{
		ID:        s.nextMsg,
		TicketID:  t.ID,
		AuthorID:  acct,
		Body:      message,
		CreatedAt: now,
	}
	if up != nil {
		m.AttachmentName = up.Name
		m.AttachmentType = up.ContentType
		m.AttachmentSize = int64(len(up.Data))
		s.atts[m.ID] = *up
	}
	s.items[t.ID] = t
	s.msgs[t.ID] = []*tickets.Message{m}
	return tickets.CreateResult{Ticket: t, Message: m, Linked: linked, NotifyDiscord: discordUserID}, nil
}

func (s *fakeTicketStore) ListForDiscord(_ context.Context, discordUserID, status string) ([]tickets.Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.linked[discordUserID]
	var out []tickets.Ticket
	for id := s.nextID; id >= 1; id-- {
		t, ok := s.items[id]
		if !ok {
			continue
		}
		if t.DiscordUserID != discordUserID && (acct == "" || t.AccountID != acct) {
			continue
		}
		if status == "active" && t.Status == "closed" {
			continue
		}
		if status != "" && status != "active" && t.Status != status {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *fakeTicketStore) List(_ context.Context, status string) ([]tickets.Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []tickets.Ticket
	for id := s.nextID; id >= 1; id-- {
		t, ok := s.items[id]
		if !ok {
			continue
		}
		if status != "" && t.Status != status {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *fakeTicketStore) Get(_ context.Context, id int64) (tickets.TicketResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return tickets.TicketResult{}, tickets.ErrNotFound
	}
	return tickets.TicketResult{Ticket: t, Messages: s.msgs[id], NotifyDiscord: t.DiscordUserID}, nil
}

func (s *fakeTicketStore) ByThread(_ context.Context, threadID string) (tickets.TicketResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.items {
		if t.DiscordThreadID == threadID {
			return tickets.TicketResult{Ticket: t, NotifyDiscord: t.DiscordUserID}, nil
		}
	}
	return tickets.TicketResult{}, tickets.ErrNotFound
}

func (s *fakeTicketStore) BindDiscord(_ context.Context, id int64, threadID, headerMessageID string) (tickets.TicketResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return tickets.TicketResult{}, tickets.ErrNotFound
	}
	t.DiscordThreadID = threadID
	t.DiscordHeaderMessageID = headerMessageID
	s.items[id] = t
	return tickets.TicketResult{Ticket: t, NotifyDiscord: t.DiscordUserID}, nil
}

func (s *fakeTicketStore) PlayerReply(_ context.Context, id int64, discordUserID, message string, up *tickets.Upload) (tickets.ReplyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return tickets.ReplyResult{}, tickets.ErrNotFound
	}
	acct := s.linked[discordUserID]
	if t.DiscordUserID != discordUserID && (acct == "" || t.AccountID != acct) {
		return tickets.ReplyResult{}, tickets.ErrNotFound
	}
	s.nextMsg++
	m := &tickets.Message{ID: s.nextMsg, TicketID: id, AuthorID: t.AccountID, Body: message}
	if up != nil {
		m.AttachmentName = up.Name
		s.atts[m.ID] = *up
	}
	t.Status = "open"
	t.Messages++
	s.items[id] = t
	s.msgs[id] = append(s.msgs[id], m)
	return tickets.ReplyResult{Ticket: t, Message: m}, nil
}

func (s *fakeTicketStore) StaffReply(_ context.Context, id int64, actor, message string, internal, closeTicket bool, up *tickets.Upload) (tickets.ReplyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return tickets.ReplyResult{}, tickets.ErrNotFound
	}
	s.nextMsg++
	m := &tickets.Message{ID: s.nextMsg, TicketID: id, AuthorID: actor, Staff: true, Internal: internal, Body: message}
	if !internal {
		t.Status = "waiting"
		if closeTicket {
			t.Status = "closed"
		}
		t.Messages++
	}
	s.items[id] = t
	s.msgs[id] = append(s.msgs[id], m)
	notify := ""
	if !internal {
		notify = t.DiscordUserID
	}
	return tickets.ReplyResult{Ticket: t, Message: m, NotifyDiscord: notify}, nil
}

func (s *fakeTicketStore) Update(_ context.Context, id int64, _ string, status, assignee *string) (tickets.TicketResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.items[id]
	if !ok {
		return tickets.TicketResult{}, tickets.ErrNotFound
	}
	if status != nil {
		t.Status = *status
	}
	if assignee != nil {
		t.Assignee = *assignee
	}
	s.items[id] = t
	return tickets.TicketResult{Ticket: t, NotifyDiscord: t.DiscordUserID}, nil
}

func (s *fakeTicketStore) FetchAttachment(_ context.Context, _, messageID int64) (tickets.Upload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.atts[messageID]
	if !ok {
		return tickets.Upload{}, tickets.ErrNotFound
	}
	return up, nil
}

type fakeTicketDiscord struct {
	mu         sync.Mutex
	nextThread int
	tags       []discordgo.ForumTag
	posts      map[string]string // threadID -> header content
	postTitles map[string]string
	postTags   map[string][]string
	archived   map[string]bool
	locked     map[string]bool
	messages   map[string][]string
	dms        map[string][]string
	dmErr      error
	parents    map[string]string
}

func newFakeTicketDiscord() *fakeTicketDiscord {
	return &fakeTicketDiscord{
		tags: []discordgo.ForumTag{
			{ID: "tag-open", Name: "Open"},
			{ID: "tag-waiting", Name: "Waiting"},
			{ID: "tag-closed", Name: "Closed"},
			{ID: "tag-switch", Name: "Switch"},
			{ID: "tag-other", Name: "Other"},
		},
		posts:      map[string]string{},
		postTitles: map[string]string{},
		postTags:   map[string][]string{},
		archived:   map[string]bool{},
		locked:     map[string]bool{},
		messages:   map[string][]string{},
		dms:        map[string][]string{},
		parents:    map[string]string{},
	}
}

func (d *fakeTicketDiscord) ForumTags(string) ([]discordgo.ForumTag, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]discordgo.ForumTag(nil), d.tags...), nil
}

func (d *fakeTicketDiscord) SetForumTags(_ string, tags []discordgo.ForumTag) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tags = tags
	return nil
}

func (d *fakeTicketDiscord) CreateForumPost(forumID, title, content string, tagIDs []string, _ []discordgo.MessageComponent) (string, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextThread++
	tid := fmt.Sprintf("9000000000000000%02d", d.nextThread)
	d.posts[tid] = content
	d.postTitles[tid] = title
	d.postTags[tid] = append([]string(nil), tagIDs...)
	d.parents[tid] = forumID
	return tid, tid, nil
}

func (d *fakeTicketDiscord) EditMessage(channelID, _ string, content string, _ []discordgo.MessageComponent) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.posts[channelID] = content
	return nil
}

func (d *fakeTicketDiscord) SendMessage(channelID, content string, _ []discordgo.MessageComponent, _ *tickets.Upload) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.messages[channelID] = append(d.messages[channelID], content)
	return fmt.Sprintf("msg-%d", len(d.messages[channelID])), nil
}

func (d *fakeTicketDiscord) EditThread(threadID string, tagIDs *[]string, archived, locked *bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if tagIDs != nil {
		d.postTags[threadID] = append([]string(nil), *tagIDs...)
	}
	if archived != nil {
		d.archived[threadID] = *archived
	}
	if locked != nil {
		d.locked[threadID] = *locked
	}
	return nil
}

func (d *fakeTicketDiscord) SendDM(userID, content string, _ []discordgo.MessageComponent, _ *tickets.Upload) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dmErr != nil {
		return d.dmErr
	}
	d.dms[userID] = append(d.dms[userID], content)
	return nil
}

func (d *fakeTicketDiscord) ChannelParentID(channelID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.parents[channelID]
}

func (d *fakeTicketDiscord) DownloadAttachment(_ context.Context, att AttachmentInfo) (*tickets.Upload, error) {
	return &tickets.Upload{Name: att.Filename, ContentType: att.ContentType, Data: []byte("file-bytes")}, nil
}

type ticketTestSender struct {
	mu   sync.Mutex
	sent []string
}

func (f *ticketTestSender) ChannelMessageSend(_, content string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.mu.Lock()
	f.sent = append(f.sent, content)
	f.mu.Unlock()
	return &discordgo.Message{Content: content}, nil
}

func newTestTicketBot() (*Bot, *fakeTicketStore, *fakeTicketDiscord) {
	st := newFakeTicketStore()
	dc := newFakeTicketDiscord()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	b := &Bot{
		prefix:   "!pakka",
		guilds:   map[string]bool{"g1": true},
		modRoles: map[string]bool{"modrole": true},
		log:      log,
	}
	tb := NewTicketBridge(TicketBridgeOptions{
		Store:        st,
		Discord:      dc,
		ForumChannel: "forum-tickets",
		PanelChannel: "chan-support",
		PublicURL:    "https://openpak.org",
		Log:          log,
	})
	b.SetTickets(tb)
	return b, st, dc
}

func TestTicketsWebsiteEventCreatesForumPostAndMirrors(t *testing.T) {
	b, st, dc := newTestTicketBot()
	// Seed a web-opened ticket in store (no Discord link at all).
	st.items[1] = tickets.Ticket{
		ID:          1,
		AccountID:   "acct-web-only",
		DisplayName: "Zelda",
		Subject:     "Cannot sign in on Switch",
		Category:    "switch",
		Status:      "open",
	}
	st.nextID = 1

	threadID, err := b.tickets.HandleWebsiteEvent(context.Background(), tickets.Event{
		Type:   "opened",
		Source: "web",
		Ticket: st.items[1],
		Message: &tickets.Message{
			ID:   10,
			Body: "Getting 2123-0011 after update",
		},
	})
	if err != nil {
		t.Fatalf("HandleWebsiteEvent opened: %v", err)
	}
	if threadID == "" {
		t.Fatal("expected forum thread ID")
	}
	if got := st.items[1].DiscordThreadID; got != threadID {
		t.Fatalf("thread not bound back to website: got %q, want %q", got, threadID)
	}
	if !strings.Contains(dc.postTitles[threadID], "#1 [switch] Cannot sign in on Switch") {
		t.Fatalf("unexpected forum title: %q", dc.postTitles[threadID])
	}
	if len(dc.messages[threadID]) != 1 || !strings.Contains(dc.messages[threadID][0], "2123-0011") {
		t.Fatalf("initial message missing from forum post: %+v", dc.messages[threadID])
	}

	// Admin UI reply mirrors to forum AND DMs player if notify_discord_user_id is set.
	st.items[1] = tickets.Ticket{
		ID:              1,
		AccountID:       "acct-web-only",
		DisplayName:     "Zelda",
		Subject:         "Cannot sign in on Switch",
		Category:        "switch",
		Status:          "waiting",
		DiscordThreadID: threadID,
	}
	_, err = b.tickets.HandleWebsiteEvent(context.Background(), tickets.Event{
		Type:          "staff_reply",
		Source:        "admin",
		Ticket:        st.items[1],
		Actor:         "acct-admin",
		NotifyDiscord: "555666777888999000",
		Message: &tickets.Message{
			ID:    11,
			Staff: true,
			Body:  "Re-run Switch Patcher.",
		},
	})
	if err != nil {
		t.Fatalf("HandleWebsiteEvent staff_reply: %v", err)
	}
	if len(dc.dms["555666777888999000"]) != 1 || !strings.Contains(dc.dms["555666777888999000"][0], "Re-run Switch Patcher") {
		t.Fatalf("expected DM to linked player, got %+v", dc.dms)
	}

	// Internal note from admin UI must NOT DM the player.
	_, err = b.tickets.HandleWebsiteEvent(context.Background(), tickets.Event{
		Type:          "staff_reply",
		Source:        "admin",
		Ticket:        st.items[1],
		Actor:         "acct-admin",
		NotifyDiscord: "555666777888999000",
		Message: &tickets.Message{
			ID:       12,
			Staff:    true,
			Internal: true,
			Body:     "Internal staff check",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dc.dms["555666777888999000"]) != 1 {
		t.Fatalf("internal note leaked to player DM: %+v", dc.dms["555666777888999000"])
	}
}

func TestTicketsDMUnlinkedUserAndModThreadCommands(t *testing.T) {
	b, st, dc := newTestTicketBot()
	ctx := context.Background()
	sender := &ticketTestSender{}

	// Unlinked user DMs Pakka (no guild, no OpenPak account link) -> opens ticket #1 + forum post.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "333444555666777888",
		AuthorName: "kirby",
		GuildID:    "",
		ChannelID:  "dm-1",
		Content:    "My Wii U won't sign in",
	})
	if len(st.items) != 1 {
		t.Fatalf("expected 1 ticket created from DM, got %d", len(st.items))
	}
	tk := st.items[1]
	if tk.AccountID != "discord:333444555666777888" || tk.DiscordThreadID == "" {
		t.Fatalf("unexpected ticket from DM: %+v", tk)
	}
	if len(dc.dms["333444555666777888"]) != 1 || !strings.Contains(dc.dms["333444555666777888"][0], "ticket #1") {
		t.Fatalf("expected DM confirmation, got %+v", dc.dms["333444555666777888"])
	}

	// Second DM appends directly to ticket #1.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "333444555666777888",
		AuthorName: "kirby",
		GuildID:    "",
		ChannelID:  "dm-1",
		Content:    "Error code 0108",
	})
	if len(st.msgs[1]) != 2 {
		t.Fatalf("expected 2 messages on ticket #1, got %d", len(st.msgs[1]))
	}

	// Plain message from a mod in the forum thread stays staff-only (not sent to player).
	dmCountBefore := len(dc.dms["333444555666777888"])
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "mod1",
		AuthorName: "admin_mod",
		GuildID:    "g1",
		ChannelID:  tk.DiscordThreadID,
		Roles:      []string{"modrole"},
		Content:    "hey team, looks like a ban appeal",
	})
	if len(dc.dms["333444555666777888"]) != dmCountBefore || len(st.msgs[1]) != 2 {
		t.Fatal("plain staff chat message should stay staff-only and not hit ticket store")
	}

	// Non-mod cannot use !reply.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "regular1",
		AuthorName: "nobody",
		GuildID:    "g1",
		ChannelID:  tk.DiscordThreadID,
		Content:    "!reply fake answer",
	})
	if len(st.msgs[1]) != 2 {
		t.Fatal("non-mod !reply should have been rejected")
	}

	// Mod uses !reply -> saves to website + DMs unlinked user + updates tag to Waiting.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "mod1",
		AuthorName: "admin_mod",
		GuildID:    "g1",
		ChannelID:  tk.DiscordThreadID,
		Roles:      []string{"modrole"},
		Content:    "!reply We lifted the lock, try again!",
	})
	if st.items[1].Status != "waiting" {
		t.Fatalf("want status=waiting after !reply, got %q", st.items[1].Status)
	}
	if len(dc.dms["333444555666777888"]) != dmCountBefore+1 || !strings.Contains(dc.dms["333444555666777888"][dmCountBefore], "We lifted the lock") {
		t.Fatalf("expected player DM from !reply, got %+v", dc.dms["333444555666777888"])
	}

	// Mod uses Claim + Close buttons -> updates assignee, status, and archives/locks thread.
	if resp := b.HandleTicketModButton(ctx, "g1", "mod1", "admin_mod", []string{"modrole"}, "pakka:ticket:claim:1"); !strings.Contains(resp, "Claimed") {
		t.Fatalf("claim button: %q", resp)
	}
	if st.items[1].Assignee == "" {
		t.Fatal("expected assignee to be set on claim")
	}
	if resp := b.HandleTicketModButton(ctx, "g1", "mod1", "admin_mod", []string{"modrole"}, "pakka:ticket:close:1"); !strings.Contains(resp, "Closed") {
		t.Fatalf("close button: %q", resp)
	}
	if st.items[1].Status != "closed" || !dc.archived[tk.DiscordThreadID] || !dc.locked[tk.DiscordThreadID] {
		t.Fatalf("expected closed+archived+locked thread, got status=%s archived=%v locked=%v",
			st.items[1].Status, dc.archived[tk.DiscordThreadID], dc.locked[tk.DiscordThreadID])
	}
}

func TestTicketsModalSubmitAndMultiTicketDM(t *testing.T) {
	b, st, dc := newTestTicketBot()
	ctx := context.Background()
	sender := &ticketTestSender{}

	// Open two tickets via modal for the same unlinked user.
	r1 := b.tickets.HandleModalSubmit(ctx, "444555666777888999", "link", "switch", "Switch issue", "First problem")
	r2 := b.tickets.HandleModalSubmit(ctx, "444555666777888999", "link", "emulator", "Harbor issue", "Second problem")
	if !strings.Contains(r1, "#1") || !strings.Contains(r2, "#2") {
		t.Fatalf("modal submits failed: %q / %q", r1, r2)
	}

	// DM with 2 active tickets prompts picker buttons, then clicking routes pending message to #2.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "444555666777888999",
		AuthorName: "link",
		GuildID:    "",
		ChannelID:  "dm-2",
		Content:    "Vulkan crashes on boot",
	})
	if len(st.msgs[2]) != 1 {
		t.Fatalf("message should wait for picker, got %d msgs on #2", len(st.msgs[2]))
	}
	routeResp := b.tickets.HandleDMRouteButton(ctx, "444555666777888999", "link", 2, false)
	if !strings.Contains(routeResp, "#2") || len(st.msgs[2]) != 2 {
		t.Fatalf("route button failed: %q msgs=%d", routeResp, len(st.msgs[2]))
	}

	// Closed-DM warning when submitting modal.
	dc.dmErr = errors.New("50007 cannot send messages to this user")
	r3 := b.tickets.HandleModalSubmit(ctx, "444555666777888999", "link", "other", "Closed DM test", "Hello")
	if !strings.Contains(r3, "DMs appear to be closed") {
		t.Fatalf("expected closed DM warning, got %q", r3)
	}
}

func TestTicketThreadsExcludedFromModerationMonitor(t *testing.T) {
	b, _, dc := newTestTicketBot()
	b.mod = moderation.New(moderation.Options{})
	dc.parents["thread-under-tickets"] = "forum-tickets"
	if b.shouldMonitorChannel("forum-tickets") {
		t.Fatal("tickets forum channel must be excluded from moderation monitor")
	}
	if b.shouldMonitorChannel("thread-under-tickets") {
		t.Fatal("threads under tickets forum must be excluded from moderation monitor")
	}
	if !b.shouldMonitorChannel("public-general") {
		t.Fatal("regular public channel should still be monitored")
	}
}

func TestTicketsSetupTagsAndPanelCommand(t *testing.T) {
	b, _, dc := newTestTicketBot()
	ctx := context.Background()
	sender := &ticketTestSender{}

	// Staff runs !pakka tickets setup-tags.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "mod1",
		AuthorName: "admin_mod",
		GuildID:    "g1",
		ChannelID:  "ops",
		Roles:      []string{"modrole"},
		Content:    "!pakka tickets setup-tags",
	})
	if len(dc.tags) < len(wantedForumTags) {
		t.Fatalf("expected all %d tags to exist, got %d", len(wantedForumTags), len(dc.tags))
	}

	// Staff runs !pakka tickets panel.
	b.Handle(ctx, sender, Incoming{
		AuthorID:   "mod1",
		AuthorName: "admin_mod",
		GuildID:    "g1",
		ChannelID:  "ops",
		Roles:      []string{"modrole"},
		Content:    "!pakka tickets panel",
	})
	if len(dc.messages["chan-support"]) != 1 || !strings.Contains(dc.messages["chan-support"][0], "no account linking required") {
		t.Fatalf("panel not posted to default panel channel: %+v", dc.messages)
	}
}

func TestAssistPrivateDraft(t *testing.T) {
	store := newFakeTicketStore()
	store.items[42] = tickets.Ticket{ID: 42, Subject: "Setup"}
	store.msgs[42] = []*tickets.Message{{Body: "Visible question"}, {Internal: true, Body: "private note"}}
	model := &fakeTriageModel{replies: []agy.Message{{Role: agy.RoleAssistant, Content: `{"verdict":"help","valid":true,"suggested_reply":"Please retry."}`}}}
	rep := &fakeTriageReplier{}
	tb := &TicketBridge{store: store, triage: NewTriageMonitor(TriageOptions{Model: model, Replier: rep, TicketsEnabled: true})}
	v, ok := tb.AssistTicket(t.Context(), 42, "staff", "draft")
	if !ok || v != "Please retry." || len(rep.staff) != 0 || len(model.prompts) != 1 || strings.Contains(model.prompts[0], "private note") || !strings.Contains(model.prompts[0], "Visible question") {
		t.Fatal("draft isolation")
	}
	if _, ok = tb.AssistTicket(t.Context(), 42, "staff", "t3"); ok {
		t.Fatal("no webhook")
	}
	st, ok := tb.AssistTicketDetail(t.Context(), 42, "staff", "t3_status", "")
	if !ok || st.Status != "none" {
		t.Fatalf("expected t3_status none, got %+v ok=%v", st, ok)
	}
}

type fakeAssistT3Trigger struct {
	opens         int
	followups     int
	lastNote      string
	lastOpenRep   TriageBugReport
	lastFollowup  T3Followup
}

func (f *fakeAssistT3Trigger) OpenThread(context.Context, TriageBugReport, string) error {
	return nil
}

func (f *fakeAssistT3Trigger) OpenThreadWithResult(_ context.Context, rep TriageBugReport, _ string) (T3OpenResult, error) {
	f.opens++
	f.lastNote = rep.Analysis
	f.lastOpenRep = rep
	return T3OpenResult{
		DeliveryID: "del-42",
		ThreadID:   "thr-42",
		ThreadURL:  "t3code://threads/thr-42",
	}, nil
}

func (f *fakeAssistT3Trigger) SendFollowup(_ context.Context, fl T3Followup) (T3OpenResult, error) {
	f.followups++
	f.lastNote = fl.Message
	f.lastFollowup = fl
	return T3OpenResult{
		DeliveryID: "del-42",
		ThreadID:   "thr-42",
		ThreadURL:  "t3code://threads/thr-42",
	}, nil
}

func TestAssistT3OpenStatusAndFollowup(t *testing.T) {
	store := newFakeTicketStore()
	store.items[99] = tickets.Ticket{ID: 99, Subject: "Matchmaking hang", Category: "bug"}
	store.msgs[99] = []*tickets.Message{
		{ID: 101, TicketID: 99, Body: "Hangs searching for room", AttachmentName: "image.png", AttachmentType: "image/png", AttachmentSize: 1234},
		{ID: 102, TicketID: 99, Body: "Second screenshot", AttachmentName: "image.png", AttachmentType: "image/png", AttachmentSize: 2345},
		{ID: 103, TicketID: 99, Internal: true, Body: "secret internal note", AttachmentName: "internal.log", AttachmentType: "text/plain", AttachmentSize: 99},
	}
	trig := &fakeAssistT3Trigger{}
	rep := &fakeTriageReplier{}
	tb := &TicketBridge{store: store, triage: NewTriageMonitor(TriageOptions{Model: &fakeTriageModel{}, T3: trig, Replier: rep, TicketsEnabled: true})}

	opened, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3", "Reproduced on Switch")
	if !ok || opened.Status != "opened" || opened.ThreadID != "thr-42" || opened.ThreadURL != "t3code://threads/thr-42" || opened.ReportID == "" {
		t.Fatalf("unexpected open result: %+v ok=%v", opened, ok)
	}
	if trig.opens != 1 || trig.lastNote != "Reproduced on Switch" {
		t.Fatalf("unexpected trigger state: %+v", trig)
	}
	if len(trig.lastOpenRep.AttachmentDetails) != 2 {
		t.Fatalf("expected 2 public attachments (distinct message IDs, internal excluded), got %+v", trig.lastOpenRep.AttachmentDetails)
	}
	d0, d1 := trig.lastOpenRep.AttachmentDetails[0], trig.lastOpenRep.AttachmentDetails[1]
	if d0.TicketID != 99 || d0.MessageID != 101 || !d0.IsImage || d0.Size != 1234 || d1.TicketID != 99 || d1.MessageID != 102 || d1.Size != 2345 {
		t.Fatalf("unexpected attachment details: %+v", trig.lastOpenRep.AttachmentDetails)
	}

	status, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3_status", "")
	if !ok || status.Status != "opened" || status.ReportID != opened.ReportID || status.ThreadURL != "t3code://threads/thr-42" {
		t.Fatalf("unexpected status result: %+v ok=%v", status, ok)
	}

	dup, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3", "")
	if !ok || dup.Status != "already_open" || trig.opens != 1 || trig.followups != 0 {
		t.Fatalf("unexpected duplicate result: %+v ok=%v trig=%+v", dup, ok, trig)
	}

	fl, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3", "Also happens on Harbor")
	if !ok || fl.Status != "followup" || trig.followups != 1 || trig.lastNote != "Also happens on Harbor" {
		t.Fatalf("unexpected followup result: %+v ok=%v trig=%+v", fl, ok, trig)
	}
	if len(trig.lastFollowup.AttachmentDetails) != 0 {
		t.Fatalf("expected no re-sent attachments on note-only followup, got %+v", trig.lastFollowup.AttachmentDetails)
	}

	// Adding a new public attachment sends ONLY that new attachment in follow-up, and not again after.
	store.msgs[99] = append(store.msgs[99], &tickets.Message{
		ID: 104, TicketID: 99, Body: "Added log", AttachmentName: "crash.log", AttachmentType: "text/plain", AttachmentSize: 555,
	})
	fl2, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3", "")
	if !ok || fl2.Status != "followup" || trig.followups != 2 {
		t.Fatalf("unexpected attachment-only followup result: %+v ok=%v trig=%+v", fl2, ok, trig)
	}
	if len(trig.lastFollowup.AttachmentDetails) != 1 || trig.lastFollowup.AttachmentDetails[0].MessageID != 104 || trig.lastFollowup.AttachmentDetails[0].Filename != "crash.log" {
		t.Fatalf("expected only new message 104 attachment, got %+v", trig.lastFollowup.AttachmentDetails)
	}
	dup2, ok := tb.AssistTicketDetail(t.Context(), 99, "staff", "t3", "")
	if !ok || dup2.Status != "already_open" || trig.followups != 2 {
		t.Fatalf("expected already_open after persisting followup attachment, got %+v ok=%v trig=%+v", dup2, ok, trig)
	}
}
