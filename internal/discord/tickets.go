package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/agy"
	"pakka/internal/tickets"
)

// maxDiscordUpload caps bot attachment uploads so unboosted servers never reject them.
const maxDiscordUpload = 8 << 20

// AttachmentInfo describes a Discord attachment on an incoming message.
type AttachmentInfo struct {
	Filename    string
	URL         string
	ContentType string
	Size        int
	TicketID    int64
	MessageID   int64
}

func collectTicketPublicAttachments(ticketID int64, msgs []*tickets.Message) ([]string, []AttachmentInfo) {
	var names []string
	var infos []AttachmentInfo
	for _, m := range msgs {
		if m == nil || m.Internal {
			continue
		}
		name := strings.TrimSpace(m.AttachmentName)
		if name == "" {
			continue
		}
		names = append(names, name)
		infos = append(infos, AttachmentInfo{
			Filename:    name,
			ContentType: strings.TrimSpace(m.AttachmentType),
			Size:        int(m.AttachmentSize),
			TicketID:    ticketID,
			MessageID:   m.ID,
		})
	}
	return names, infos
}

// TicketDiscord abstracts Discord forum, thread, DM, and message calls so
// TicketBridge is unit-testable without live Discord connectivity.
type TicketDiscord interface {
	ForumTags(forumChannelID string) ([]discordgo.ForumTag, error)
	SetForumTags(forumChannelID string, tags []discordgo.ForumTag) error
	CreateForumPost(forumChannelID, title, content string, tagIDs []string, components []discordgo.MessageComponent) (threadID, headerMsgID string, err error)
	EditMessage(channelID, messageID, content string, components []discordgo.MessageComponent) error
	SendMessage(channelID, content string, components []discordgo.MessageComponent, file *tickets.Upload) (string, error)
	EditThread(threadID string, tagIDs *[]string, archived, locked *bool) error
	SendDM(userID, content string, components []discordgo.MessageComponent, file *tickets.Upload) error
	ChannelParentID(channelID string) string
	DownloadAttachment(ctx context.Context, att AttachmentInfo) (*tickets.Upload, error)
}

type sessionTicketDiscord struct {
	s      *discordgo.Session
	redact []string
	http   *http.Client

	parentMu    sync.Mutex
	parentCache map[string]string
}

func newSessionTicketDiscord(s *discordgo.Session, redact []string) *sessionTicketDiscord {
	return &sessionTicketDiscord{
		s:           s,
		redact:      redact,
		http:        &http.Client{Timeout: 15 * time.Second},
		parentCache: map[string]string{},
	}
}

func (d *sessionTicketDiscord) clean(text string) string {
	return truncate(RedactWith(text, d.redact))
}

func (d *sessionTicketDiscord) ForumTags(forumChannelID string) ([]discordgo.ForumTag, error) {
	ch, err := d.s.Channel(forumChannelID)
	if err != nil {
		return nil, err
	}
	return ch.AvailableTags, nil
}

func (d *sessionTicketDiscord) SetForumTags(forumChannelID string, tags []discordgo.ForumTag) error {
	_, err := d.s.ChannelEdit(forumChannelID, &discordgo.ChannelEdit{
		AvailableTags: &tags,
	})
	return err
}

func (d *sessionTicketDiscord) CreateForumPost(forumChannelID, title, content string, tagIDs []string, components []discordgo.MessageComponent) (string, string, error) {
	th, err := d.s.ForumThreadStartComplex(forumChannelID, &discordgo.ThreadStart{
		Name:                truncateRunes(title, 100),
		AutoArchiveDuration: 10080, // 7 days
		AppliedTags:         tagIDs,
	}, &discordgo.MessageSend{
		Content:    d.clean(content),
		Components: components,
	})
	if err != nil {
		return "", "", err
	}
	// In Discord forum channels, the starter message ID equals the thread ID.
	return th.ID, th.ID, nil
}

func (d *sessionTicketDiscord) EditMessage(channelID, messageID, content string, components []discordgo.MessageComponent) error {
	text := d.clean(content)
	if components == nil {
		components = []discordgo.MessageComponent{}
	}
	_, err := d.s.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:    channelID,
		ID:         messageID,
		Content:    &text,
		Components: &components,
	})
	return err
}

func (d *sessionTicketDiscord) SendMessage(channelID, content string, components []discordgo.MessageComponent, file *tickets.Upload) (string, error) {
	send := &discordgo.MessageSend{
		Content:    d.clean(content),
		Components: components,
	}
	if file != nil && len(file.Data) > 0 && len(file.Data) <= maxDiscordUpload {
		name := file.Name
		if name == "" {
			name = "attachment.bin"
		}
		send.Files = []*discordgo.File{{
			Name:        name,
			ContentType: file.ContentType,
			Reader:      bytes.NewReader(file.Data),
		}}
	}
	msg, err := d.s.ChannelMessageSendComplex(channelID, send)
	if err != nil {
		return "", err
	}
	return msg.ID, nil
}

func (d *sessionTicketDiscord) EditThread(threadID string, tagIDs *[]string, archived, locked *bool) error {
	_, err := d.s.ChannelEdit(threadID, &discordgo.ChannelEdit{
		AppliedTags: tagIDs,
		Archived:    archived,
		Locked:      locked,
	})
	return err
}

func (d *sessionTicketDiscord) SendDM(userID, content string, components []discordgo.MessageComponent, file *tickets.Upload) error {
	ch, err := d.s.UserChannelCreate(userID)
	if err != nil {
		return err
	}
	_, err = d.SendMessage(ch.ID, content, components, file)
	return err
}

func (d *sessionTicketDiscord) ChannelParentID(channelID string) string {
	if channelID == "" || d.s == nil {
		return ""
	}
	d.parentMu.Lock()
	if p, ok := d.parentCache[channelID]; ok {
		d.parentMu.Unlock()
		return p
	}
	d.parentMu.Unlock()
	ch, err := d.s.Channel(channelID)
	if err != nil {
		return ""
	}
	d.parentMu.Lock()
	if len(d.parentCache) > 2048 {
		d.parentCache = map[string]string{}
	}
	d.parentCache[channelID] = ch.ParentID
	d.parentMu.Unlock()
	return ch.ParentID
}

func (d *sessionTicketDiscord) DownloadAttachment(ctx context.Context, att AttachmentInfo) (*tickets.Upload, error) {
	if att.URL == "" {
		return nil, nil
	}
	if att.Size > tickets.MaxAttachment {
		return nil, fmt.Errorf("attachment %q exceeds 10 MB limit", att.Filename)
	}
	if !strings.HasPrefix(att.URL, "https://cdn.discordapp.com/") && !strings.HasPrefix(att.URL, "https://media.discordapp.net/") {
		return nil, errors.New("unsupported attachment URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, att.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download attachment: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, tickets.MaxAttachment+1))
	if err != nil {
		return nil, err
	}
	if len(data) > tickets.MaxAttachment {
		return nil, fmt.Errorf("attachment %q exceeds 10 MB limit", att.Filename)
	}
	return &tickets.Upload{
		Name:        att.Filename,
		ContentType: att.ContentType,
		Data:        data,
	}, nil
}

// TicketBridge connects website's ticket store to a single Discord Forum
// channel (#tickets) for moderators, plus Discord panel/modal and DM entry
// points for players (with no Discord-account linking required).
type TicketBridge struct {
	store        tickets.Store
	discord      TicketDiscord
	forumChannel string
	panelChannel string
	publicURL    string
	triage       *TriageMonitor
	log          *slog.Logger

	mu           sync.Mutex
	knownThreads map[string]int64 // threadID -> ticketID
	tagCache     []discordgo.ForumTag
	tagCacheAt   time.Time
	pendingDMs   map[string]pendingDM // userID -> message waiting for ticket picker
}

type pendingDM struct {
	content string
	upload  *tickets.Upload
	at      time.Time
}

// TicketBridgeOptions configures a TicketBridge.
type TicketBridgeOptions struct {
	Store        tickets.Store
	Discord      TicketDiscord
	ForumChannel string
	PanelChannel string
	PublicURL    string
	Log          *slog.Logger
}

// NewTicketBridge builds a TicketBridge.
func NewTicketBridge(opts TicketBridgeOptions) *TicketBridge {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	pub := strings.TrimRight(strings.TrimSpace(opts.PublicURL), "/")
	if pub == "" {
		pub = "https://openpak.org"
	}
	return &TicketBridge{
		store:        opts.Store,
		discord:      opts.Discord,
		forumChannel: strings.TrimSpace(opts.ForumChannel),
		panelChannel: strings.TrimSpace(opts.PanelChannel),
		publicURL:    pub,
		log:          log,
		knownThreads: map[string]int64{},
		pendingDMs:   map[string]pendingDM{},
	}
}

// SetTickets attaches the unified ticket bridge to the Discord bot.
func (b *Bot) SetTickets(tb *TicketBridge) {
	b.tickets = tb
}

// SetTriage attaches the Neon triage monitor so newly opened tickets are
// verified in their #tickets forum thread and can launch T3 Code threads.
func (tb *TicketBridge) SetTriage(tm *TriageMonitor) {
	if tb != nil {
		tb.triage = tm
	}
}

// TicketBridge returns the attached ticket bridge (nil when disabled).
func (b *Bot) TicketBridge() *TicketBridge { return b.tickets }

// NewTicketDiscord builds a *discordgo.Session-backed TicketDiscord adapter.
func (b *Bot) NewTicketDiscord() TicketDiscord {
	if b.session == nil {
		return nil
	}
	return newSessionTicketDiscord(b.session, b.redactExtra)
}

type ticketCategorySpec struct {
	Slug        string
	Label       string
	Description string
	TagName     string
}

var ticketCategorySpecs = []ticketCategorySpec{
	{Slug: "wii-ds", Label: "Wii / DS", Description: "Wii or Nintendo DS WFC setup, patching, or games", TagName: "Wii / DS"},
	{Slug: "wiiu-3ds", Label: "Wii U / 3DS", Description: "Wii U or 3DS setup, NNID, eShop, or games", TagName: "Wii U / 3DS"},
	{Slug: "switch", Label: "Nintendo Switch", Description: "Switch patcher, online play, eShop, or error codes", TagName: "Switch"},
	{Slug: "ps3", Label: "PlayStation 3", Description: "PS3 sign-in, trophies, store, or online games", TagName: "PS3"},
	{Slug: "ps4", Label: "PlayStation 4", Description: "PS4 network setup, account, or online play", TagName: "PS4"},
	{Slug: "ps5", Label: "PlayStation 5", Description: "PS5 network setup, account, or online play", TagName: "PS5"},
	{Slug: "xbox", Label: "Original Xbox", Description: "Original Xbox Live setup or games", TagName: "Original Xbox"},
	{Slug: "xbox360", Label: "Xbox 360", Description: "Xbox 360 Live setup, profile, or games", TagName: "Xbox 360"},
	{Slug: "emulator", Label: "Emulators (Harbor / Azahar / etc.)", Description: "Harbor, Azahar, melonDS, Quay, or Marina issues", TagName: "Emulator"},
	{Slug: "network", Label: "Network & Online", Description: "Connection problems, NAT, matchmaking, or outages", TagName: "Network"},
	{Slug: "account", Label: "OpenPak Account", Description: "Sign-in, lockout, password, or profile help", TagName: "Account"},
	{Slug: "saves", Label: "Cloud Saves", Description: "Save Data Cloud sync, backup, or restore", TagName: "Saves"},
	{Slug: "app", Label: "OpenPak App / Website", Description: "Mobile app or openpak.org website issues", TagName: "App"},
	{Slug: "other", Label: "Other", Description: "Anything else we can help with", TagName: "Other"},
}

var wantedForumTags = []string{
	"Open", "Waiting", "Closed",
	"Wii / DS", "Wii U / 3DS", "Switch",
	"PS3", "PS4", "PS5",
	"Original Xbox", "Xbox 360",
	"Emulator", "Network", "Account", "Saves", "App", "Other", "Takedown",
}

func categoryLabel(slug string) string {
	for _, c := range ticketCategorySpecs {
		if c.Slug == slug {
			return c.Label
		}
	}
	if slug == "takedown" {
		return "Takedown"
	}
	return slug
}

func categoryTagName(slug string) string {
	for _, c := range ticketCategorySpecs {
		if c.Slug == slug {
			return c.TagName
		}
	}
	if slug == "takedown" {
		return "Takedown"
	}
	return slug
}

func statusTagName(status string) string {
	switch status {
	case "open":
		return "Open"
	case "waiting":
		return "Waiting"
	case "closed":
		return "Closed"
	default:
		return status
	}
}

func (tb *TicketBridge) forumTags() []discordgo.ForumTag {
	if tb.discord == nil || tb.forumChannel == "" {
		return nil
	}
	tb.mu.Lock()
	if len(tb.tagCache) > 0 && time.Since(tb.tagCacheAt) < 10*time.Minute {
		out := tb.tagCache
		tb.mu.Unlock()
		return out
	}
	tb.mu.Unlock()
	tags, err := tb.discord.ForumTags(tb.forumChannel)
	if err != nil {
		tb.log.Warn("tickets: list forum tags failed", "err", err)
		return nil
	}
	tb.mu.Lock()
	tb.tagCache = tags
	tb.tagCacheAt = time.Now()
	tb.mu.Unlock()
	return tags
}

func (tb *TicketBridge) resolveTags(status, category string) []string {
	tags := tb.forumTags()
	if len(tags) == 0 {
		return nil
	}
	find := func(names ...string) string {
		for _, want := range names {
			w := strings.ToLower(strings.TrimSpace(want))
			if w == "" {
				continue
			}
			for _, t := range tags {
				if strings.ToLower(strings.TrimSpace(t.Name)) == w {
					return t.ID
				}
			}
		}
		return ""
	}
	var ids []string
	if id := find(statusTagName(status), status); id != "" {
		ids = append(ids, id)
	}
	if id := find(categoryTagName(category), category); id != "" {
		if len(ids) == 0 || ids[0] != id {
			ids = append(ids, id)
		}
	}
	if len(ids) > 5 {
		ids = ids[:5]
	}
	return ids
}

// SetupForumTags adds any missing status/category tags to the staff forum channel.
func (tb *TicketBridge) SetupForumTags() (int, error) {
	if tb.discord == nil || tb.forumChannel == "" {
		return 0, errors.New("tickets forum channel is not configured")
	}
	existing, err := tb.discord.ForumTags(tb.forumChannel)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, t := range existing {
		seen[strings.ToLower(strings.TrimSpace(t.Name))] = true
	}
	added := 0
	merged := append([]discordgo.ForumTag(nil), existing...)
	for _, name := range wantedForumTags {
		if seen[strings.ToLower(name)] {
			continue
		}
		if len(merged) >= 20 { // Discord forum max 20 tags
			break
		}
		merged = append(merged, discordgo.ForumTag{Name: name})
		added++
	}
	if added == 0 {
		return 0, nil
	}
	if err := tb.discord.SetForumTags(tb.forumChannel, merged); err != nil {
		return 0, err
	}
	tb.mu.Lock()
	tb.tagCache = nil
	tb.mu.Unlock()
	return added, nil
}

func (tb *TicketBridge) rememberThread(threadID string, ticketID int64) {
	if threadID == "" || ticketID == 0 {
		return
	}
	tb.mu.Lock()
	tb.knownThreads[threadID] = ticketID
	tb.mu.Unlock()
}

func (tb *TicketBridge) isKnownTicketChannel(channelID string) bool {
	if tb == nil || channelID == "" {
		return false
	}
	if channelID == tb.forumChannel {
		return true
	}
	tb.mu.Lock()
	_, ok := tb.knownThreads[channelID]
	tb.mu.Unlock()
	if ok {
		return true
	}
	if tb.discord != nil && tb.forumChannel != "" {
		return tb.discord.ChannelParentID(channelID) == tb.forumChannel
	}
	return false
}

func formatForumTitle(t tickets.Ticket) string {
	return truncateRunes(fmt.Sprintf("#%d [%s] %s", t.ID, t.Category, strings.TrimSpace(t.Subject)), 100)
}

func (tb *TicketBridge) formatHeader(t tickets.Ticket, source string) string {
	var sb strings.Builder
	badge := strings.ToUpper(t.Status)
	if badge == "" {
		badge = "OPEN"
	}
	fmt.Fprintf(&sb, "**Ticket #%d** · `%s` · `%s`\n", t.ID, badge, t.Category)
	fmt.Fprintf(&sb, "**Subject:** %s\n", t.Subject)

	requester := strings.TrimSpace(t.DisplayName)
	if requester == "" {
		requester = t.AccountID
	}
	var identity []string
	if t.DiscordUserID != "" {
		identity = append(identity, fmt.Sprintf("<@%s>", t.DiscordUserID))
	}
	if t.AccountID != "" {
		if strings.HasPrefix(t.AccountID, "discord:") {
			identity = append(identity, "unlinked Discord user")
		} else {
			identity = append(identity, fmt.Sprintf("account `%s`", t.AccountID))
		}
	}
	if len(identity) > 0 {
		fmt.Fprintf(&sb, "**From:** %s (%s)\n", requester, strings.Join(identity, " · "))
	} else {
		fmt.Fprintf(&sb, "**From:** %s\n", requester)
	}
	if source != "" {
		fmt.Fprintf(&sb, "**Source:** `%s`", source)
	}
	assignee := t.Assignee
	if assignee == "" {
		assignee = "Unassigned"
	}
	if source != "" {
		fmt.Fprintf(&sb, " · **Assignee:** %s\n", assignee)
	} else {
		fmt.Fprintf(&sb, "**Assignee:** %s\n", assignee)
	}
	fmt.Fprintf(&sb, "**Admin UI:** %s/admin/tickets/%d\n", tb.publicURL, t.ID)
	sb.WriteString("Commands here: `!reply <msg>` · `!note <msg>` · `!t3 [note]` · `!close [msg]` · `!reopen` · `!claim` (plain messages stay staff-only)")
	return sb.String()
}

func ticketHeaderComponents(t tickets.Ticket) []discordgo.MessageComponent {
	idStr := strconv.FormatInt(t.ID, 10)
	if t.Status == "closed" {
		return []discordgo.MessageComponent{
			discordgo.ActionsRow{Components: []discordgo.MessageComponent{
				discordgo.Button{
					Label:    "Reopen",
					Style:    discordgo.SuccessButton,
					CustomID: "pakka:ticket:reopen:" + idStr,
				},
			}},
		}
	}
	claimBtn := discordgo.Button{
		Label:    "Claim",
		Style:    discordgo.PrimaryButton,
		CustomID: "pakka:ticket:claim:" + idStr,
	}
	if t.Assignee != "" {
		claimBtn = discordgo.Button{
			Label:    "Unclaim",
			Style:    discordgo.SecondaryButton,
			CustomID: "pakka:ticket:unclaim:" + idStr,
		}
	}
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			claimBtn,
			discordgo.Button{
				Label:    "Close",
				Style:    discordgo.DangerButton,
				CustomID: "pakka:ticket:close:" + idStr,
			},
		}},
	}
}

func (tb *TicketBridge) ensureForumPost(ctx context.Context, t tickets.Ticket, source string) (tickets.Ticket, bool, error) {
	if t.DiscordThreadID != "" {
		tb.rememberThread(t.DiscordThreadID, t.ID)
		return t, false, nil
	}
	if tb.discord == nil || tb.forumChannel == "" {
		return t, false, errors.New("tickets forum channel is not configured")
	}
	tags := tb.resolveTags(t.Status, t.Category)
	threadID, headerID, err := tb.discord.CreateForumPost(
		tb.forumChannel,
		formatForumTitle(t),
		tb.formatHeader(t, source),
		tags,
		ticketHeaderComponents(t),
	)
	if err != nil {
		return t, false, err
	}
	t.DiscordThreadID = threadID
	t.DiscordHeaderMessageID = headerID
	tb.rememberThread(threadID, t.ID)
	if tb.store != nil {
		if _, err := tb.store.BindDiscord(ctx, t.ID, threadID, headerID); err != nil {
			tb.log.Warn("tickets: bind discord thread failed", "ticket", t.ID, "thread", threadID, "err", err)
		}
	}
	return t, true, nil
}

func (tb *TicketBridge) syncForumState(t tickets.Ticket, source string) {
	if tb.discord == nil || t.DiscordThreadID == "" {
		return
	}
	closed := t.Status == "closed"
	archived := closed
	locked := closed
	tags := tb.resolveTags(t.Status, t.Category)
	var tagsPtr *[]string
	if len(tags) > 0 {
		tagsPtr = &tags
	}
	// When reopening an archived thread, unarchive first so message edits succeed.
	if !closed {
		if err := tb.discord.EditThread(t.DiscordThreadID, tagsPtr, &archived, &locked); err != nil {
			tb.log.Warn("tickets: unarchive/tag thread failed", "ticket", t.ID, "err", err)
		}
	}
	headerID := t.DiscordHeaderMessageID
	if headerID == "" {
		headerID = t.DiscordThreadID
	}
	if err := tb.discord.EditMessage(t.DiscordThreadID, headerID, tb.formatHeader(t, source), ticketHeaderComponents(t)); err != nil {
		tb.log.Warn("tickets: edit header failed", "ticket", t.ID, "err", err)
	}
	if closed {
		if err := tb.discord.EditThread(t.DiscordThreadID, tagsPtr, &archived, &locked); err != nil {
			tb.log.Warn("tickets: archive/lock thread failed", "ticket", t.ID, "err", err)
		}
	}
}

func (tb *TicketBridge) collectTicketPublicImages(ctx context.Context, ticketID int64, msgs []*tickets.Message) []agy.Image {
	if tb == nil || tb.store == nil || len(msgs) == 0 {
		return nil
	}
	var out []agy.Image
	total := 0
	for _, m := range msgs {
		if len(out) >= agy.MaxImagesPerCall {
			break
		}
		if m == nil || m.Internal || m.AttachmentName == "" {
			continue
		}
		if !isViewableImageAttachment(m.AttachmentName, m.AttachmentType) {
			continue
		}
		if m.AttachmentSize > agy.MaxImageBytes {
			continue
		}
		up, err := tb.store.FetchAttachment(ctx, ticketID, m.ID)
		if err != nil {
			continue
		}
		ct := up.ContentType
		if ct == "" {
			ct = m.AttachmentType
		}
		img, err := agy.PrepareImage(m.AttachmentName, ct, up.Data)
		if err != nil || total+len(img.Data) > agy.MaxTotalImageBytes {
			continue
		}
		total += len(img.Data)
		out = append(out, img)
	}
	return out
}

func (tb *TicketBridge) fetchAttachmentForDiscord(ctx context.Context, ticketID int64, msg *tickets.Message) (*tickets.Upload, string) {
	if msg == nil || msg.AttachmentName == "" || tb.store == nil {
		return nil, ""
	}
	if msg.AttachmentSize > maxDiscordUpload {
		return nil, fmt.Sprintf("\n📎 Attachment `%s` (%.1f MB) — view in %s/admin/tickets/%d",
			msg.AttachmentName, float64(msg.AttachmentSize)/(1<<20), tb.publicURL, ticketID)
	}
	up, err := tb.store.FetchAttachment(ctx, ticketID, msg.ID)
	if err != nil {
		tb.log.Warn("tickets: fetch attachment failed", "ticket", ticketID, "message", msg.ID, "err", err)
		return nil, fmt.Sprintf("\n📎 Attachment `%s` — view in %s/admin/tickets/%d", msg.AttachmentName, tb.publicURL, ticketID)
	}
	up.Name = msg.AttachmentName
	if up.ContentType == "" {
		up.ContentType = msg.AttachmentType
	}
	return &up, ""
}

// HandleWebsiteEvent mirrors a ticket lifecycle event from website (/help, app,
// or /admin/tickets) into the staff #tickets Discord Forum channel and DMs
// Discord-linked players when staff reply from the web admin UI.
func (tb *TicketBridge) HandleWebsiteEvent(ctx context.Context, ev tickets.Event) (string, error) {
	if tb == nil || tb.discord == nil || tb.forumChannel == "" {
		return "", errors.New("tickets bridge not configured")
	}
	t, created, err := tb.ensureForumPost(ctx, ev.Ticket, ev.Source)
	if err != nil {
		return "", err
	}
	switch ev.Type {
	case "opened":
		if ev.Message != nil {
			up, attNote := tb.fetchAttachmentForDiscord(ctx, t.ID, ev.Message)
			author := t.DisplayName
			if author == "" {
				author = t.AccountID
			}
			body := fmt.Sprintf("💬 **%s** (`%s`):\n%s%s", author, ev.Source, ev.Message.Body, attNote)
			if _, err := tb.discord.SendMessage(t.DiscordThreadID, body, nil, up); err != nil {
				return t.DiscordThreadID, err
			}
			tb.submitTicketTriage(t, ev.Source, ev.Message.Body, ev.Message.AttachmentName, up)
		}
	case "player_reply":
		if !created {
			tb.syncForumState(t, ev.Source)
		}
		if ev.Message != nil {
			up, attNote := tb.fetchAttachmentForDiscord(ctx, t.ID, ev.Message)
			author := t.DisplayName
			if author == "" {
				author = t.AccountID
			}
			body := fmt.Sprintf("💬 **%s** (`%s`):\n%s%s", author, ev.Source, ev.Message.Body, attNote)
			if _, err := tb.discord.SendMessage(t.DiscordThreadID, body, nil, up); err != nil {
				return t.DiscordThreadID, err
			}
		}
	case "staff_reply":
		if !created {
			// Unarchive before posting if needed, then update state after posting.
			if t.Status == "closed" {
				f := false
				_ = tb.discord.EditThread(t.DiscordThreadID, nil, &f, &f)
			}
		}
		if ev.Message != nil {
			up, attNote := tb.fetchAttachmentForDiscord(ctx, t.ID, ev.Message)
			actor := ev.Actor
			if actor == "" {
				actor = "staff"
			}
			var body string
			if ev.Message.Internal {
				body = fmt.Sprintf("📝 **Internal note** by `%s` (`%s`):\n%s%s", actor, ev.Source, ev.Message.Body, attNote)
			} else {
				body = fmt.Sprintf("🛡️ **Staff reply** by `%s` (`%s`):\n%s%s", actor, ev.Source, ev.Message.Body, attNote)
			}
			if _, err := tb.discord.SendMessage(t.DiscordThreadID, body, nil, up); err != nil {
				return t.DiscordThreadID, err
			}
			// Mirror public admin-UI replies to Discord DM when the player is on Discord.
			if !ev.Message.Internal && ev.NotifyDiscord != "" {
				dmText := fmt.Sprintf("**Support reply on ticket #%d** (*%s*):\n%s\n\n_Reply to this DM to respond._",
					t.ID, t.Subject, ev.Message.Body)
				if err := tb.discord.SendDM(ev.NotifyDiscord, dmText, nil, up); err != nil {
					tb.log.Warn("tickets: DM player failed", "ticket", t.ID, "user", ev.NotifyDiscord, "err", err)
				}
			}
		}
		tb.syncForumState(t, ev.Source)
	case "updated":
		if !created {
			tb.syncForumState(t, ev.Source)
		}
	}
	return t.DiscordThreadID, nil
}

// PostPanel posts the public "Open a Support Ticket" button panel in channelID.
func (tb *TicketBridge) PostPanel(channelID string) (string, error) {
	if channelID == "" {
		channelID = tb.panelChannel
	}
	if channelID == "" {
		return "", errors.New("no panel channel specified (set PAKKA_DISCORD_TICKET_PANEL_CHANNEL or pass a channel ID)")
	}
	if tb.discord == nil {
		return "", errors.New("discord unavailable")
	}
	content := "**Need help with OpenPak?**\n" +
		"Click the button below to open a private support ticket with our moderators — **no account linking required**.\n" +
		"You can also DM me directly anytime, or open a ticket on https://openpak.org/help."
	components := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{
				Label:    "Open a Support Ticket",
				Style:    discordgo.PrimaryButton,
				CustomID: "pakka:ticket:open",
			},
		}},
	}
	return tb.discord.SendMessage(channelID, content, components, nil)
}

// openFromDiscord creates a website ticket (linked or unlinked) and opens its
// staff #tickets forum post.
func (tb *TicketBridge) openFromDiscord(ctx context.Context, userID, username, subject, category, message string, up *tickets.Upload) (tickets.CreateResult, error) {
	res, err := tb.store.Create(ctx, userID, username, subject, category, message, up)
	if err != nil {
		return res, err
	}
	t, _, err := tb.ensureForumPost(ctx, res.Ticket, "discord")
	if err != nil {
		tb.log.Error("tickets: create forum post failed", "ticket", res.Ticket.ID, "err", err)
		return res, nil
	}
	res.Ticket = t
	author := t.DisplayName
	if author == "" {
		author = username
	}
	body := fmt.Sprintf("💬 **%s** (`discord` · <@%s>):\n%s", author, userID, message)
	if _, err := tb.discord.SendMessage(t.DiscordThreadID, body, nil, up); err != nil {
		tb.log.Warn("tickets: post first message to forum failed", "ticket", t.ID, "err", err)
	}
	attName := ""
	if up != nil {
		attName = up.Name
	}
	tb.submitTicketTriage(t, "discord", message, attName, up)
	return res, nil
}

func (tb *TicketBridge) submitTicketTriage(t tickets.Ticket, source, body, attName string, up *tickets.Upload) {
	if tb == nil || tb.triage == nil || t.DiscordThreadID == "" {
		return
	}
	authorID := t.DiscordUserID
	if authorID == "" {
		authorID = t.AccountID
	}
	authorName := strings.TrimSpace(t.DisplayName)
	if authorName == "" {
		authorName = authorID
	}
	var images []agy.Image
	if up != nil && len(up.Data) > 0 && isViewableImageAttachment(up.Name, up.ContentType) {
		if img, err := agy.PrepareImage(up.Name, up.ContentType, up.Data); err == nil {
			images = append(images, img)
		}
	}
	tb.triage.SubmitTicket(TicketTriageInput{
		TicketID:       t.ID,
		Subject:        t.Subject,
		Category:       t.Category,
		Source:         source,
		AuthorID:       authorID,
		AuthorName:     authorName,
		Body:           body,
		AttachmentName: attName,
		Images:         images,
		ThreadID:       t.DiscordThreadID,
		AdminURL:       fmt.Sprintf("%s/admin/tickets/%d", tb.publicURL, t.ID),
	})
}

// handleDM processes a direct message from a Discord user (Modmail style).
// No OpenPak account linking is required.
func (tb *TicketBridge) handleDM(ctx context.Context, in Incoming) {
	if tb == nil || tb.store == nil || tb.discord == nil {
		return
	}
	text := strings.TrimSpace(in.Content)
	var up *tickets.Upload
	if len(in.Attachments) > 0 {
		dl, err := tb.discord.DownloadAttachment(ctx, in.Attachments[0])
		if err != nil {
			_ = tb.discord.SendDM(in.AuthorID, "Could not attach file: "+err.Error(), nil, nil)
			return
		}
		up = dl
	}
	if text == "" && up == nil {
		return
	}
	if text == "" && up != nil {
		text = fmt.Sprintf("(attached %s)", up.Name)
	}

	// Explicit "#123 <message>" routes straight to ticket #123 (even if closed).
	if targetID, rest, ok := parseExplicitTicketPrefix(text); ok {
		if rest == "" && up != nil {
			rest = fmt.Sprintf("(attached %s)", up.Name)
		}
		if rest == "" {
			_ = tb.discord.SendDM(in.AuthorID, fmt.Sprintf("Include a message after `#%d`.", targetID), nil, nil)
			return
		}
		tb.deliverDMReply(ctx, in.AuthorID, in.AuthorName, targetID, rest, up)
		return
	}

	active, err := tb.store.ListForDiscord(ctx, in.AuthorID, "active")
	if err != nil {
		tb.log.Error("tickets: list for DM failed", "user", in.AuthorID, "err", err)
		_ = tb.discord.SendDM(in.AuthorID, "I couldn't reach the support desk right now. Please try again in a moment.", nil, nil)
		return
	}

	switch len(active) {
	case 0:
		subject := subjectFromDM(text, up)
		res, err := tb.openFromDiscord(ctx, in.AuthorID, in.AuthorName, subject, "other", text, up)
		if err != nil {
			_ = tb.discord.SendDM(in.AuthorID, "Could not open ticket: "+err.Error(), nil, nil)
			return
		}
		extra := ""
		if res.Linked {
			extra = fmt.Sprintf(" You can also view it at %s/help/%d.", tb.publicURL, res.Ticket.ID)
		}
		_ = tb.discord.SendDM(in.AuthorID, fmt.Sprintf(
			"Opened **ticket #%d** (*%s*). Our moderators will reply to you right here — send another message anytime to add details or screenshots.%s",
			res.Ticket.ID, res.Ticket.Subject, extra), nil, nil)
	case 1:
		tb.deliverDMReply(ctx, in.AuthorID, in.AuthorName, active[0].ID, text, up)
	default:
		tb.mu.Lock()
		tb.prunePendingLocked()
		tb.pendingDMs[in.AuthorID] = pendingDM{content: text, upload: up, at: time.Now()}
		tb.mu.Unlock()
		var btns []discordgo.MessageComponent
		limit := min(len(active), 4)
		for _, t := range active[:limit] {
			btns = append(btns, discordgo.Button{
				Label:    truncateRunes(fmt.Sprintf("#%d: %s", t.ID, t.Subject), 80),
				Style:    discordgo.PrimaryButton,
				CustomID: fmt.Sprintf("pakka:ticket:dmroute:%d", t.ID),
			})
		}
		btns = append(btns, discordgo.Button{
			Label:    "Open New Ticket",
			Style:    discordgo.SecondaryButton,
			CustomID: "pakka:ticket:dmnew",
		})
		_ = tb.discord.SendDM(in.AuthorID,
			"You have multiple open tickets — choose which one to send your message to (or prefix future messages with `#123`):",
			[]discordgo.MessageComponent{discordgo.ActionsRow{Components: btns}}, nil)
	}
}

func (tb *TicketBridge) prunePendingLocked() {
	cutoff := time.Now().Add(-15 * time.Minute)
	for k, v := range tb.pendingDMs {
		if v.at.Before(cutoff) {
			delete(tb.pendingDMs, k)
		}
	}
}

func (tb *TicketBridge) deliverDMReply(ctx context.Context, userID, username string, ticketID int64, text string, up *tickets.Upload) {
	res, err := tb.store.PlayerReply(ctx, ticketID, userID, text, up)
	if err != nil {
		if errors.Is(err, tickets.ErrNotFound) {
			_ = tb.discord.SendDM(userID, fmt.Sprintf("I couldn't find ticket #%d for your account.", ticketID), nil, nil)
			return
		}
		_ = tb.discord.SendDM(userID, "Could not add reply: "+err.Error(), nil, nil)
		return
	}
	t, created, err := tb.ensureForumPost(ctx, res.Ticket, "discord")
	if err != nil {
		tb.log.Error("tickets: ensure forum post on DM reply failed", "ticket", ticketID, "err", err)
	} else {
		if !created {
			tb.syncForumState(t, "discord")
		}
		author := t.DisplayName
		if author == "" {
			author = username
		}
		body := fmt.Sprintf("💬 **%s** (`discord` · <@%s>):\n%s", author, userID, text)
		if _, err := tb.discord.SendMessage(t.DiscordThreadID, body, nil, up); err != nil {
			tb.log.Warn("tickets: mirror DM reply to forum failed", "ticket", ticketID, "err", err)
		}
	}
	_ = tb.discord.SendDM(userID, fmt.Sprintf("Added to **ticket #%d**.", ticketID), nil, nil)
}

func parseExplicitTicketPrefix(text string) (int64, string, bool) {
	if !strings.HasPrefix(text, "#") {
		return 0, "", false
	}
	fields := strings.SplitN(text[1:], " ", 2)
	id, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || id <= 0 {
		return 0, "", false
	}
	rest := ""
	if len(fields) == 2 {
		rest = strings.TrimSpace(fields[1])
	}
	return id, rest, true
}

func subjectFromDM(text string, up *tickets.Upload) string {
	line := strings.TrimSpace(strings.Split(text, "\n")[0])
	if line == "" && up != nil {
		line = "Support request (" + up.Name + ")"
	}
	if line == "" {
		line = "Discord support request"
	}
	return truncateRunes(line, 80)
}

// handleThreadCommand handles !reply, !r, !note, !close, !reopen, !claim, !unclaim
// inside a staff #tickets forum post. Plain messages return handled=false so
// staff can discuss privately without ever messaging the player.
func (tb *TicketBridge) handleThreadCommand(ctx context.Context, b *Bot, sender Sender, in Incoming) bool {
	if tb == nil || tb.store == nil || tb.discord == nil {
		return false
	}
	content := strings.TrimSpace(in.Content)
	if !strings.HasPrefix(content, "!") {
		return false
	}
	parts := strings.SplitN(content, " ", 2)
	cmd := strings.ToLower(parts[0])
	rest := ""
	if len(parts) == 2 {
		rest = strings.TrimSpace(parts[1])
	}
	switch cmd {
	case "!reply", "!r", "!note", "!close", "!reopen", "!claim", "!unclaim", "!t3":
	default:
		return false
	}

	// Only act inside threads bound to a ticket.
	ticketRes, err := tb.store.ByThread(ctx, in.ChannelID)
	if err != nil {
		if !errors.Is(err, tickets.ErrNotFound) {
			tb.log.Warn("tickets: lookup by thread failed", "channel", in.ChannelID, "err", err)
		}
		return false
	}
	t := ticketRes.Ticket
	tb.rememberThread(in.ChannelID, t.ID)

	if !b.isMod(in.GuildID, in.AuthorID, in.Roles) {
		b.reply(sender, in.ChannelID, "Only moderators can manage support tickets.")
		return true
	}

	actor := "discord:" + in.AuthorID
	if in.AuthorName != "" {
		actor = in.AuthorName + " (discord:" + in.AuthorID + ")"
	}
	var up *tickets.Upload
	if len(in.Attachments) > 0 && (cmd == "!reply" || cmd == "!r" || cmd == "!note" || cmd == "!close") {
		dl, err := tb.discord.DownloadAttachment(ctx, in.Attachments[0])
		if err != nil {
			b.reply(sender, in.ChannelID, "Attachment error: "+err.Error())
			return true
		}
		up = dl
	}

	switch cmd {
	case "!reply", "!r":
		if rest == "" && up == nil {
			b.reply(sender, in.ChannelID, "Usage: `!reply <message>` (you can also attach a file)")
			return true
		}
		if rest == "" {
			rest = fmt.Sprintf("(attached %s)", up.Name)
		}
		tb.execStaffReply(ctx, b, sender, in.ChannelID, t, actor, rest, false, false, up)
	case "!note":
		if rest == "" && up == nil {
			b.reply(sender, in.ChannelID, "Usage: `!note <internal staff note>`")
			return true
		}
		if rest == "" {
			rest = fmt.Sprintf("(attached %s)", up.Name)
		}
		tb.execStaffReply(ctx, b, sender, in.ChannelID, t, actor, rest, true, false, up)
	case "!close":
		if rest != "" || up != nil {
			if rest == "" {
				rest = fmt.Sprintf("(attached %s)", up.Name)
			}
			tb.execStaffReply(ctx, b, sender, in.ChannelID, t, actor, rest, false, true, up)
			return true
		}
		closed := "closed"
		res, err := tb.store.Update(ctx, t.ID, actor, &closed, nil)
		if err != nil {
			b.reply(sender, in.ChannelID, "Close failed: "+err.Error())
			return true
		}
		if res.NotifyDiscord != "" {
			_ = tb.discord.SendDM(res.NotifyDiscord,
				fmt.Sprintf("**Ticket #%d** (*%s*) has been marked closed. Reply to this DM anytime if you still need help.", t.ID, t.Subject),
				nil, nil)
		}
		b.reply(sender, in.ChannelID, fmt.Sprintf("Closed ticket #%d.", t.ID))
		tb.syncForumState(res.Ticket, "discord")
	case "!reopen":
		open := "open"
		res, err := tb.store.Update(ctx, t.ID, actor, &open, nil)
		if err != nil {
			b.reply(sender, in.ChannelID, "Reopen failed: "+err.Error())
			return true
		}
		tb.syncForumState(res.Ticket, "discord")
		b.reply(sender, in.ChannelID, fmt.Sprintf("Reopened ticket #%d.", t.ID))
	case "!claim":
		assignee := actor
		res, err := tb.store.Update(ctx, t.ID, actor, nil, &assignee)
		if err != nil {
			b.reply(sender, in.ChannelID, "Claim failed: "+err.Error())
			return true
		}
		tb.syncForumState(res.Ticket, "discord")
		b.reply(sender, in.ChannelID, fmt.Sprintf("Claimed ticket #%d as %s.", t.ID, assignee))
	case "!unclaim":
		empty := ""
		res, err := tb.store.Update(ctx, t.ID, actor, nil, &empty)
		if err != nil {
			b.reply(sender, in.ChannelID, "Unclaim failed: "+err.Error())
			return true
		}
		tb.syncForumState(res.Ticket, "discord")
		b.reply(sender, in.ChannelID, fmt.Sprintf("Unclaimed ticket #%d.", t.ID))
	case "!t3":
		if tb.triage == nil {
			b.reply(sender, in.ChannelID, "T3 triage is not configured.")
			return true
		}
		var bodyParts []string
		for _, m := range ticketRes.Messages {
			if m == nil || m.Internal {
				continue
			}
			if m.Body != "" {
				bodyParts = append(bodyParts, m.Body)
			}
		}
		attNames, attInfos := collectTicketPublicAttachments(t.ID, ticketRes.Messages)
		attInfos = append(attInfos, in.Attachments...)
		var firstAtt string
		if len(attNames) > 0 {
			firstAtt = attNames[0]
		}
		authorID := t.DiscordUserID
		if authorID == "" {
			authorID = t.AccountID
		}
		reply := tb.triage.TriggerManualTicketT3(ctx, TicketTriageInput{
			TicketID:        t.ID,
			Subject:         t.Subject,
			Category:        t.Category,
			Source:          "ticket",
			AuthorID:        authorID,
			AuthorName:      t.DisplayName,
			Body:            strings.Join(bodyParts, "\n---\n"),
			AttachmentName:  firstAtt,
			AttachmentNames: attNames,
			Attachments:     attInfos,
			ThreadID:        in.ChannelID,
			AdminURL:        fmt.Sprintf("%s/admin/tickets/%d", tb.publicURL, t.ID),
		}, in.AuthorID, rest)
		b.reply(sender, in.ChannelID, reply)
	}
	return true
}

func (tb *TicketBridge) execStaffReply(ctx context.Context, b *Bot, sender Sender, channelID string, t tickets.Ticket, actor, body string, internal, closeTicket bool, up *tickets.Upload) {
	res, err := tb.store.StaffReply(ctx, t.ID, actor, body, internal, closeTicket, up)
	if err != nil {
		b.reply(sender, channelID, "Failed to save reply: "+err.Error())
		return
	}
	if internal {
		b.reply(sender, channelID, fmt.Sprintf("Saved internal note on ticket #%d (staff only).", t.ID))
		return
	}

	var channels []string
	if !strings.HasPrefix(res.Ticket.AccountID, "discord:") {
		channels = append(channels, "Web/App")
	}
	dmWarn := ""
	if res.NotifyDiscord != "" {
		header := fmt.Sprintf("**Support reply on ticket #%d** (*%s*):", t.ID, t.Subject)
		footer := "\n\n_Reply to this DM to respond._"
		if closeTicket {
			footer = "\n\n_This ticket is now marked closed. Reply to this DM anytime if you still need help._"
		}
		dmText := header + "\n" + body + footer
		if err := tb.discord.SendDM(res.NotifyDiscord, dmText, nil, up); err != nil {
			tb.log.Warn("tickets: DM player failed", "ticket", t.ID, "user", res.NotifyDiscord, "err", err)
			dmWarn = fmt.Sprintf(" (⚠ could not DM <@%s>: DMs closed)", res.NotifyDiscord)
		} else {
			channels = append(channels, "Discord DM")
		}
	}
	statusNote := "Sent reply"
	if closeTicket {
		statusNote = "Sent reply & closed ticket"
	}
	if len(channels) > 0 {
		statusNote += " via " + strings.Join(channels, " + ")
	}
	b.reply(sender, channelID, statusNote+dmWarn+".")
	tb.syncForumState(res.Ticket, "discord")
}

// handleTicketInteraction handles pakka:ticket:* buttons, select menus, and modals.
func (b *Bot) handleTicketInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if b.tickets == nil {
		respondEphemeral(s, i, "Support tickets are not configured.")
		return
	}
	userID, username, roles := interactionActor(i)

	switch i.Type {
	case discordgo.InteractionMessageComponent:
		data := i.MessageComponentData()
		cid := data.CustomID
		switch {
		case cid == "pakka:ticket:open":
			opts := make([]discordgo.SelectMenuOption, 0, len(ticketCategorySpecs))
			for _, c := range ticketCategorySpecs {
				opts = append(opts, discordgo.SelectMenuOption{
					Label:       c.Label,
					Value:       c.Slug,
					Description: c.Description,
				})
			}
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: "Choose a category for your support ticket:",
					Flags:   discordgo.MessageFlagsEphemeral,
					Components: []discordgo.MessageComponent{
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.SelectMenu{
								CustomID:    "pakka:ticket:cat",
								Placeholder: "Select a category...",
								Options:     opts,
							},
						}},
					},
				},
			})

		case cid == "pakka:ticket:cat":
			if len(data.Values) == 0 {
				respondEphemeral(s, i, "Please pick a category.")
				return
			}
			cat := data.Values[0]
			_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseModal,
				Data: &discordgo.InteractionResponseData{
					CustomID: "pakka:ticket:modal:" + cat,
					Title:    truncateRunes("Support Ticket — "+categoryLabel(cat), 45),
					Components: []discordgo.MessageComponent{
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.TextInput{
								CustomID:    "subject",
								Label:       "Subject",
								Style:       discordgo.TextInputShort,
								Placeholder: "Short summary (e.g. Error 2123-0011 on Switch)",
								Required:    true,
								MaxLength:   200,
							},
						}},
						discordgo.ActionsRow{Components: []discordgo.MessageComponent{
							discordgo.TextInput{
								CustomID:    "message",
								Label:       "How can we help?",
								Style:       discordgo.TextInputParagraph,
								Placeholder: "Include console/emulator, firmware/version, error code, and what you tried. Never paste prod.keys or passwords.",
								Required:    true,
								MaxLength:   4000,
							},
						}},
					},
				},
			})

		case strings.HasPrefix(cid, "pakka:ticket:dmroute:"):
			idStr := strings.TrimPrefix(cid, "pakka:ticket:dmroute:")
			ticketID, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil || ticketID <= 0 {
				respondEphemeral(s, i, "Invalid ticket.")
				return
			}
			reply := b.tickets.HandleDMRouteButton(context.Background(), userID, username, ticketID, false)
			respondEphemeral(s, i, reply)

		case cid == "pakka:ticket:dmnew":
			reply := b.tickets.HandleDMRouteButton(context.Background(), userID, username, 0, true)
			respondEphemeral(s, i, reply)

		default:
			reply := b.HandleTicketModButton(context.Background(), i.GuildID, userID, username, roles, cid)
			respondEphemeral(s, i, reply)
		}

	case discordgo.InteractionModalSubmit:
		data := i.ModalSubmitData()
		if !strings.HasPrefix(data.CustomID, "pakka:ticket:modal:") {
			return
		}
		cat := strings.TrimPrefix(data.CustomID, "pakka:ticket:modal:")
		subject := modalValue(data.Components, "subject")
		message := modalValue(data.Components, "message")
		reply := b.tickets.HandleModalSubmit(context.Background(), userID, username, cat, subject, message)
		respondEphemeral(s, i, reply)
	}
}

// HandleModalSubmit processes a submitted Discord ticket modal (unit-testable).
func (tb *TicketBridge) HandleModalSubmit(ctx context.Context, userID, username, category, subject, message string) string {
	if tb == nil || tb.store == nil {
		return "Support tickets are not configured."
	}
	res, err := tb.openFromDiscord(ctx, userID, username, subject, category, message, nil)
	if err != nil {
		return "Could not open ticket: " + err.Error()
	}
	dmNote := "Check your DMs from Pakka — reply there anytime to add details or screenshots."
	if tb.discord != nil {
		extra := ""
		if res.Linked {
			extra = fmt.Sprintf(" You can also view it at %s/help/%d.", tb.publicURL, res.Ticket.ID)
		}
		if err := tb.discord.SendDM(userID, fmt.Sprintf(
			"Opened **ticket #%d** (*%s*). Our moderators will reply to you right here — reply to this DM anytime to add details or screenshots.%s",
			res.Ticket.ID, res.Ticket.Subject, extra), nil, nil); err != nil {
			dmNote = "⚠ I couldn't DM you (your DMs appear to be closed). Please allow DMs from server members so you can receive replies here"
			if res.Linked {
				dmNote += fmt.Sprintf(", or track the ticket at %s/help/%d.", tb.publicURL, res.Ticket.ID)
			} else {
				dmNote += "."
			}
		}
	}
	return fmt.Sprintf("Opened **ticket #%d** (*%s*). %s", res.Ticket.ID, res.Ticket.Subject, dmNote)
}

// HandleDMRouteButton resolves a pending DM when the user had multiple open tickets.
func (tb *TicketBridge) HandleDMRouteButton(ctx context.Context, userID, username string, ticketID int64, openNew bool) string {
	tb.mu.Lock()
	tb.prunePendingLocked()
	pend, ok := tb.pendingDMs[userID]
	if ok {
		delete(tb.pendingDMs, userID)
	}
	tb.mu.Unlock()
	if !ok {
		return "That pending message expired. Please send your message again (you can prefix `#<id>` to pick a ticket)."
	}
	if openNew {
		res, err := tb.openFromDiscord(ctx, userID, username, subjectFromDM(pend.content, pend.upload), "other", pend.content, pend.upload)
		if err != nil {
			return "Could not open ticket: " + err.Error()
		}
		return fmt.Sprintf("Opened new **ticket #%d** (*%s*).", res.Ticket.ID, res.Ticket.Subject)
	}
	tb.deliverDMReply(ctx, userID, username, ticketID, pend.content, pend.upload)
	return fmt.Sprintf("Sent your message to **ticket #%d**.", ticketID)
}

// HandleTicketModButton processes Claim / Unclaim / Close / Reopen buttons on a
// staff #tickets forum starter message.
func (b *Bot) HandleTicketModButton(ctx context.Context, guildID, authorID, authorName string, roles []string, customID string) string {
	if b.tickets == nil || b.tickets.store == nil {
		return "Support tickets are not configured."
	}
	if !b.isMod(guildID, authorID, roles) {
		return "Only moderators can manage support tickets."
	}
	parts := strings.Split(customID, ":")
	if len(parts) != 4 || parts[0] != "pakka" || parts[1] != "ticket" {
		return "Unknown ticket action."
	}
	action := parts[2]
	id, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || id <= 0 {
		return "Invalid ticket ID."
	}
	actor := "discord:" + authorID
	if authorName != "" {
		actor = authorName + " (discord:" + authorID + ")"
	}
	var status, assignee *string
	var verb string
	switch action {
	case "claim":
		assignee, verb = &actor, "Claimed"
	case "unclaim":
		empty := ""
		assignee, verb = &empty, "Unclaimed"
	case "close":
		c := "closed"
		status, verb = &c, "Closed"
	case "reopen":
		o := "open"
		status, verb = &o, "Reopened"
	default:
		return "Unknown ticket action."
	}
	res, err := b.tickets.store.Update(ctx, id, actor, status, assignee)
	if err != nil {
		return "Ticket update failed: " + err.Error()
	}
	if action == "close" && res.NotifyDiscord != "" && b.tickets.discord != nil {
		_ = b.tickets.discord.SendDM(res.NotifyDiscord,
			fmt.Sprintf("**Ticket #%d** (*%s*) has been marked closed. Reply to this DM anytime if you still need help.", res.Ticket.ID, res.Ticket.Subject),
			nil, nil)
	}
	b.tickets.syncForumState(res.Ticket, "discord")
	return fmt.Sprintf("%s ticket #%d.", verb, res.Ticket.ID)
}

// cmdTickets handles `!pakka tickets panel|setup-tags|list` (staff only).
func (b *Bot) cmdTickets(ctx context.Context, in Incoming, args []string) string {
	if b.tickets == nil {
		return "tickets bridge is not configured (set PAKKA_DISCORD_TICKETS_FORUM and PAKKA_TICKETS_WEBSITE_KEY)"
	}
	if !b.isMod(in.GuildID, in.AuthorID, in.Roles) {
		return "tickets commands are staff only"
	}
	if len(args) == 0 {
		return "usage: `tickets panel [channel-id] | setup-tags | list [open|waiting|closed]`"
	}
	switch args[0] {
	case "panel":
		ch := in.ChannelID
		if len(args) > 1 {
			ch = strings.Trim(args[1], "<#>")
		} else if b.tickets.panelChannel != "" {
			ch = b.tickets.panelChannel
		}
		if _, err := b.tickets.PostPanel(ch); err != nil {
			return "post ticket panel failed: " + err.Error()
		}
		return fmt.Sprintf("posted support ticket panel in <#%s>", ch)
	case "setup-tags":
		added, err := b.tickets.SetupForumTags()
		if err != nil {
			return "setup forum tags failed: " + err.Error()
		}
		if added == 0 {
			return "all status and category tags already exist on the tickets forum"
		}
		return fmt.Sprintf("added %d missing tags to the tickets forum", added)
	case "list":
		status := "open"
		if len(args) > 1 {
			status = strings.ToLower(args[1])
			if status == "all" {
				status = ""
			}
		}
		ts, err := b.tickets.store.List(ctx, status)
		if err != nil {
			return "list tickets failed: " + err.Error()
		}
		if len(ts) == 0 {
			return "no matching tickets"
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "**Tickets** (%d)\n", len(ts))
		limit := min(len(ts), 15)
		for _, t := range ts[:limit] {
			link := ""
			if t.DiscordThreadID != "" {
				link = fmt.Sprintf(" (<#%s>)", t.DiscordThreadID)
			}
			fmt.Fprintf(&sb, "`#%d` [%s/%s] %s%s\n", t.ID, t.Status, t.Category, t.Subject, link)
		}
		return sb.String()
	default:
		return fmt.Sprintf("unknown tickets subcommand %q", args[0])
	}
}

func interactionActor(i *discordgo.InteractionCreate) (id, username string, roles []string) {
	if i.Member != nil {
		if i.Member.User != nil {
			id = i.Member.User.ID
			username = i.Member.User.Username
		}
		roles = i.Member.Roles
		return
	}
	if i.User != nil {
		id = i.User.ID
		username = i.User.Username
	}
	return
}

func respondEphemeral(s *discordgo.Session, i *discordgo.InteractionCreate, content string) {
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: truncate(content),
			Flags:   discordgo.MessageFlagsEphemeral,
		},
	})
}

func modalValue(rows []discordgo.MessageComponent, customID string) string {
	for _, row := range rows {
		ar, ok := row.(*discordgo.ActionsRow)
		if !ok {
			if v, ok2 := row.(discordgo.ActionsRow); ok2 {
				ar = &v
			} else {
				continue
			}
		}
		for _, comp := range ar.Components {
			switch ti := comp.(type) {
			case *discordgo.TextInput:
				if ti.CustomID == customID {
					return strings.TrimSpace(ti.Value)
				}
			case discordgo.TextInput:
				if ti.CustomID == customID {
					return strings.TrimSpace(ti.Value)
				}
			}
		}
	}
	return ""
}

func truncateRunes(s string, max int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= max {
		return string(runes)
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

// AssistTicket uses the existing triage pipeline without publishing a draft to Discord.
// TicketAssistResult holds the result of a staff ticket assist action (draft, t3, or t3_status).
type TicketAssistResult struct {
	Result     string `json:"result,omitempty"`
	Status     string `json:"status,omitempty"`
	ReportID   string `json:"report_id,omitempty"`
	ThreadID   string `json:"t3_thread_id,omitempty"`
	ThreadURL  string `json:"t3_thread_url,omitempty"`
	DeliveryID string `json:"t3_delivery_id,omitempty"`
}

func (tb *TicketBridge) AssistTicket(ctx context.Context, id int64, actor, action string) (string, bool) {
	res, ok := tb.AssistTicketDetail(ctx, id, actor, action, "")
	return res.Result, ok
}

func (tb *TicketBridge) AssistTicketDetail(ctx context.Context, id int64, actor, action, note string) (TicketAssistResult, bool) {
	if tb == nil || tb.triage == nil || tb.store == nil {
		return TicketAssistResult{}, false
	}
	if action == "t3_status" {
		if rep, ok := tb.triage.TicketT3State(id); ok {
			return TicketAssistResult{
				Status:     "opened",
				ReportID:   rep.ID,
				ThreadID:   rep.T3ThreadID,
				ThreadURL:  rep.T3ThreadURL,
				DeliveryID: rep.T3DeliveryID,
			}, true
		}
		return TicketAssistResult{Status: "none"}, true
	}
	res, err := tb.store.Get(ctx, id)
	if err != nil {
		return TicketAssistResult{}, false
	}
	t := res.Ticket
	if t.ID != id {
		return TicketAssistResult{}, false
	}
	var parts []string
	for _, m := range res.Messages {
		if m == nil || m.Internal {
			continue
		}
		if m.Body != "" {
			parts = append(parts, m.Body)
		}
	}
	attNames, attInfos := collectTicketPublicAttachments(id, res.Messages)
	var firstAtt string
	if len(attNames) > 0 {
		firstAtt = attNames[0]
	}
	authorID := t.DiscordUserID
	if authorID == "" {
		authorID = t.AccountID
	}
	in := TicketTriageInput{
		TicketID:        id,
		Subject:         t.Subject,
		Category:        t.Category,
		Source:          "app",
		AuthorID:        authorID,
		AuthorName:      t.DisplayName,
		Body:            strings.Join(parts, "\n---\n"),
		AttachmentName:  firstAtt,
		AttachmentNames: attNames,
		Attachments:     attInfos,
		ThreadID:        t.DiscordThreadID,
		AdminURL:        fmt.Sprintf("%s/admin/tickets/%d", tb.publicURL, id),
	}
	switch action {
	case "draft":
		in.Images = tb.collectTicketPublicImages(ctx, id, res.Messages)
		images := tb.triage.collectTicketImages(ctx, in)
		out, err := tb.triage.evaluateTicket(ctx, in, images)
		if err == nil && strings.TrimSpace(out.SuggestedReply) != "" {
			return TicketAssistResult{Result: strings.TrimSpace(out.SuggestedReply)}, true
		}
	case "t3":
		msg, status, rep, ok := tb.triage.TriggerManualTicketT3Result(ctx, in, actor, note)
		if ok {
			return TicketAssistResult{
				Result:     msg,
				Status:     status,
				ReportID:   rep.ID,
				ThreadID:   rep.T3ThreadID,
				ThreadURL:  rep.T3ThreadURL,
				DeliveryID: rep.T3DeliveryID,
			}, true
		}
	}
	return TicketAssistResult{}, false
}
