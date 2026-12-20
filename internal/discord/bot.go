// Package discord connects a Discord bot to the shared harness core:
// !pakka run and !pakka investigate execute the same in-process runner
// and investigator the HTTP API uses.
package discord

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/agy"
	"pakka/internal/config"
	"pakka/internal/diagnostics"
	"pakka/internal/eshop"
	"pakka/internal/helpforum"
	"pakka/internal/investigate"
	"pakka/internal/moderation"
)

// maxMessage is Discord's message length limit.
const maxMessage = 2000

// Sender posts replies; *discordgo.Session satisfies it.
type Sender interface {
	ChannelMessageSend(channelID, content string, options ...discordgo.RequestOption) (*discordgo.Message, error)
}

// Incoming is the handler input, decoupled from the gateway event.
type Incoming struct {
	SentAt           time.Time
	AuthorID         string
	AuthorName       string
	AuthorBot        bool
	GuildID          string
	ChannelID        string
	MessageID        string
	ReplyToMessageID string
	ReplyToAuthorID  string
	ReplyToBot       bool
	DirectMention    bool
	Roles            []string
	Content          string
	Attachments      []AttachmentInfo
}

// Bot serves Pakka commands on Discord.
type Bot struct {
	session          *discordgo.Session
	runner           *diagnostics.Runner
	investigator     *investigate.Investigator
	model            investigate.Model // nil without agy CLI configured; live investigate unavailable
	prefix           string
	guilds           map[string]bool // empty = all guilds
	channels         map[string]bool // empty = all channels
	ops              map[string]bool // empty = investigate unrestricted
	modRoles         map[string]bool // empty = owner only
	ownerLookup      func(guildID string) (string, error)
	staffGuild       string
	roleLookup       func(guildID string) ([]string, error)
	ownRoles         map[string]map[string]bool // guild ID -> bot's role IDs
	roleMu           sync.Mutex
	agentMonitor     *Monitor
	agentWatcher     *LogWatcher
	eshopWatcher     *eshop.Watcher
	shop             *ShopAdmin
	splatfest        SplatfestAdmin
	events           LiveEventsAdmin
	publisher        PublisherAdmin      // nil = no publish commands
	mod              *moderation.Service // nil = chat moderation monitor off
	modReviewChannel string
	modChannels      map[string]bool // empty = all non-staff channels
	modExec          ModExecutor
	modCtx           modContextReader
	modAction        sync.Mutex
	tickets          *TicketBridge      // nil = unified Discord/website ticket bridge off
	triage           *TriageMonitor     // nil = #help / #bug-reports Neon triage off
	helpForum        *helpforum.Service // nil = Community Help forum sync/fast-path off
	staff            map[string]string  // post_notice name -> channel ID
	router           *Router            // nil = support routing disabled
	faq              *FAQ               // nil = FAQ answers disabled (follows the router)
	ownID            string
	redactExtra      []string // internal endpoints/hostnames, never posted to chat
	log              *slog.Logger
	gate             func(userID string) (string, bool) // nil = no account gate
	imageFetcher     ImageFetcher
	msgAttFetcher    func(channelID, messageID string) ([]AttachmentInfo, error)
}

// New builds the bot (no network yet). routerClient (typically the fast
// monitor tier) may be nil; support routing then classifies by keywords alone.
func New(cfg config.Config, runner *diagnostics.Runner, inv *investigate.Investigator, model investigate.Model, routerClient *agy.Client, log *slog.Logger) (*Bot, error) {
	s, err := discordgo.New("Bot " + cfg.DiscordToken)
	if err != nil {
		return nil, err
	}
	// discordgo defaults to LogError, which hides gateway close/reconnect
	// warnings (e.g. disallowed-intent 4014 loops). Warnings surface them.
	s.LogLevel = discordgo.LogWarning
	s.AddHandler(func(_ *discordgo.Session, _ *discordgo.Disconnect) {
		log.Warn("discord gateway disconnected, reconnecting")
	})
	s.Identify.Intents = discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages | discordgo.IntentsMessageContent | discordgo.IntentsGuildMembers
	b := &Bot{
		session: s, runner: runner, investigator: inv, model: model,
		prefix: cfg.DiscordPrefix, guilds: toSet(cfg.DiscordGuilds),
		channels: toSet(cfg.DiscordChannels), ops: toSet(cfg.DiscordOpsChannels),
		modRoles:    toSet(cfg.DiscordModRoles),
		router:      NewRouterFromConfig(cfg, routerClient),
		redactExtra: RedactExtras(cfg),
		log:         log,
		staffGuild:  cfg.DiscordStaffGuild,
		staff: map[string]string{
			"modlog": cfg.LogModChannel,
			"ops":    cfg.LogOpsChannel,
			"alerts": cfg.AlertsChannel,
		},
	}
	for name, id := range b.staff {
		if id == cfg.DiscordStatusChannel {
			delete(b.staff, name)
		}
	}
	b.ownerLookup = func(guildID string) (string, error) {
		g, err := s.Guild(guildID)
		if err != nil {
			return "", err
		}
		return g.OwnerID, nil
	}
	b.roleLookup = func(guildID string) ([]string, error) {
		m, err := s.GuildMember(guildID, b.ownID)
		if err != nil {
			return nil, err
		}
		return m.Roles, nil
	}
	b.imageFetcher = NewDiscordImageFetcher(log)
	b.msgAttFetcher = func(channelID, messageID string) ([]AttachmentInfo, error) {
		if s == nil || channelID == "" || messageID == "" {
			return nil, nil
		}
		msg, err := s.ChannelMessage(channelID, messageID)
		if err != nil {
			return nil, err
		}
		return discordAttachments(msg.Attachments), nil
	}
	s.AddHandler(b.onMessage)
	s.AddHandler(b.onMessageUpdate)
	s.AddHandler(b.onInteraction)
	log.Info("support routing", "state", b.router.Describe())
	if b.router != nil {
		b.faq = NewFAQ(cfg.MatchmakingChannel, time.Hour, log)
		log.Info("faq answers enabled")
	}
	return b, nil
}

func toSet(ids []string) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func hasAnyRole(allowed map[string]bool, roles []string) bool {
	for _, r := range roles {
		if allowed[r] {
			return true
		}
	}
	return false
}

// Verify current ownership for each privileged request. A cached owner
// would retain access after a guild transfer.
func (b *Bot) isOwner(guildID, authorID string) bool {
	if b.ownerLookup == nil || guildID == "" || authorID == "" {
		return false
	}
	owner, err := b.ownerLookup(guildID)
	return err == nil && owner == authorID
}

// hasOwnRole reports whether roleID is one of the bot's roles in the guild,
// caching one REST lookup per guild. False without a lookup or on failure.
func (b *Bot) hasOwnRole(guildID, roleID string) bool {
	if b.roleLookup == nil || guildID == "" || roleID == "" {
		return false
	}
	b.roleMu.Lock()
	if b.ownRoles == nil {
		b.ownRoles = map[string]map[string]bool{}
	}
	roles, ok := b.ownRoles[guildID]
	b.roleMu.Unlock()
	if !ok {
		list, err := b.roleLookup(guildID)
		if err != nil {
			return false
		}
		roles = toSet(list)
		b.roleMu.Lock()
		b.ownRoles[guildID] = roles
		b.roleMu.Unlock()
	}
	return roles[roleID]
}

// Session exposes the gateway session for the monitor and welcomer senders.
func (b *Bot) Session() *discordgo.Session { return b.session }

// Start opens the gateway connection.
func (b *Bot) Start() error {
	if err := b.session.Open(); err != nil {
		return err
	}
	// discordgo never populates State.User; resolve self over REST so
	// mention detection and the self-message guard have an ID to match.
	u, err := b.session.User("@me")
	if err != nil {
		b.session.Close()
		return fmt.Errorf("resolve self user: %w", err)
	}
	b.ownID = u.ID
	b.log.Info("discord self resolved", "id", u.ID)
	return nil
}

// Stop closes the gateway connection.
func (b *Bot) Stop() error {
	if b.session == nil {
		return nil
	}
	return b.session.Close()
}

func discordAttachments(atts []*discordgo.MessageAttachment) []AttachmentInfo {
	var out []AttachmentInfo
	for _, a := range atts {
		if a == nil {
			continue
		}
		rawURL := strings.TrimSpace(a.URL)
		if rawURL == "" {
			rawURL = strings.TrimSpace(a.ProxyURL)
		}
		out = append(out, AttachmentInfo{
			Filename:    a.Filename,
			URL:         rawURL,
			ContentType: a.ContentType,
			Size:        a.Size,
		})
	}
	return out
}

func attachmentNames(atts []AttachmentInfo) []string {
	var names []string
	for _, a := range atts {
		if name := strings.TrimSpace(a.Filename); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func (b *Bot) isStaffMember(guildID, authorID string) bool {
	if guildID == "" || authorID == "" {
		return false
	}
	if b.isOwner(guildID, authorID) {
		return true
	}
	if len(b.modRoles) == 0 || b.session == nil {
		return false
	}
	m, err := b.session.GuildMember(guildID, authorID)
	if err != nil || m == nil {
		return false
	}
	return hasAnyRole(b.modRoles, m.Roles)
}

func (b *Bot) botChannelKind(channelID string) string {
	if channelID == "" {
		return ""
	}
	if b.triage != nil && b.triage.Watches(channelID) {
		return b.triage.ChannelKind(channelID)
	}
	if b.router != nil {
		return b.router.ScopeKind(channelID)
	}
	return ""
}

func (b *Bot) targetsBot(content, replyToAuthorID string) bool {
	if b.ownID != "" {
		if replyToAuthorID == b.ownID {
			return true
		}
		if strings.Contains(content, "<@"+b.ownID+">") || strings.Contains(content, "<@!"+b.ownID+">") {
			return true
		}
	}
	if b.prefix != "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(content)), strings.ToLower(b.prefix)) {
		return true
	}
	return false
}

func (b *Bot) submitModeration(in Incoming) {
	if in.AuthorBot || (b.ownID != "" && in.AuthorID == b.ownID) || in.GuildID == "" {
		return
	}
	if len(b.guilds) > 0 && !b.guilds[in.GuildID] {
		return
	}
	if !b.shouldMonitorChannel(in.ChannelID) {
		return
	}
	content := strings.TrimSpace(in.Content)
	attNames := attachmentNames(in.Attachments)
	if content == "" && len(attNames) == 0 {
		return
	}
	b.mod.Submit(moderation.Message{
		Gateway:          !in.SentAt.IsZero(),
		Timestamp:        in.SentAt,
		Source:           "discord",
		GuildID:          in.GuildID,
		RoomID:           in.ChannelID,
		MessageID:        in.MessageID,
		ReplyToMessageID: in.ReplyToMessageID,
		AuthorID:         in.AuthorID,
		AuthorName:       in.AuthorName,
		AuthorStaff:      hasAnyRole(b.modRoles, in.Roles),
		BotChannelKind:   b.botChannelKind(in.ChannelID),
		TargetsBot:       b.targetsBot(content, in.ReplyToAuthorID),
		Content:          content,
		Attachments:      attNames,
	})
}

func (b *Bot) onMessage(s *discordgo.Session, m *discordgo.MessageCreate) {
	if m == nil || m.Message == nil || m.Author == nil {
		return
	}
	var replyMsgID, replyAuthorID string
	if m.MessageReference != nil {
		replyMsgID = m.MessageReference.MessageID
	}
	if m.ReferencedMessage != nil && m.ReferencedMessage.Author != nil {
		replyAuthorID = m.ReferencedMessage.Author.ID
	}
	b.Handle(context.Background(), s, Incoming{
		SentAt:           m.Timestamp,
		AuthorID:         m.Author.ID,
		AuthorName:       m.Author.Username,
		AuthorBot:        m.Author.Bot,
		GuildID:          m.GuildID,
		ChannelID:        m.ChannelID,
		MessageID:        m.ID,
		ReplyToMessageID: replyMsgID,
		ReplyToAuthorID:  replyAuthorID,
		Roles:            memberRoles(m.Member),
		Content:          m.Content,
		Attachments:      discordAttachments(m.Attachments),
	})
}

func (b *Bot) onMessageUpdate(_ *discordgo.Session, m *discordgo.MessageUpdate) {
	if m == nil || m.Message == nil || m.Author == nil {
		return
	}
	sentAt := m.Timestamp
	if sentAt.IsZero() {
		if ts, err := discordgo.SnowflakeTimestamp(m.ID); err == nil {
			sentAt = ts.UTC()
		}
	}
	var replyMsgID string
	if m.MessageReference != nil {
		replyMsgID = m.MessageReference.MessageID
	}
	b.HandleEdit(Incoming{
		SentAt:           sentAt,
		AuthorID:         m.Author.ID,
		AuthorName:       m.Author.Username,
		AuthorBot:        m.Author.Bot,
		GuildID:          m.GuildID,
		ChannelID:        m.ChannelID,
		MessageID:        m.ID,
		ReplyToMessageID: replyMsgID,
		Roles:            memberRoles(m.Member),
		Content:          m.Content,
		Attachments:      discordAttachments(m.Attachments),
	})
}

// HandleEdit screens edited guild messages without re-running commands, FAQ, or triage.
func (b *Bot) HandleEdit(in Incoming) {
	b.submitModeration(in)
}

// memberRoles reads guild role IDs off the gateway event (nil-safe: DMs
// carry no member, and can never satisfy a moderator gate).
func memberRoles(m *discordgo.Member) []string {
	if m == nil {
		return nil
	}
	return m.Roles
}

// Handle parses one message and replies. Pure logic over Sender: unit-testable.
func (b *Bot) Handle(ctx context.Context, sender Sender, in Incoming) {
	if in.AuthorBot {
		return
	}
	if b.ownID != "" && in.AuthorID == b.ownID {
		return
	}
	// Direct messages route to the ticket bridge (Modmail style) when enabled,
	// bypassing the guild allowlist so unlinked players can DM Pakka for help.
	if in.GuildID == "" && b.tickets != nil {
		b.tickets.handleDM(ctx, in)
		return
	}
	if len(b.guilds) > 0 && !b.guilds[in.GuildID] {
		return
	}
	if b.tickets != nil && b.tickets.handleThreadCommand(ctx, b, sender, in) {
		return
	}
	content := strings.TrimSpace(in.Content)
	b.submitModeration(in)
	if rest, roleID, ok := b.stripMention(content); ok {
		// In watched #help / #bug-reports channels, let non-moderators who
		// @Pakka-mention the bot go through Neon triage instead of being
		// silently dropped by the privileged moderator mention gate.
		if b.canUsePrivilegedMention(in) {
			b.handleMention(ctx, sender, in, rest, roleID)
		} else if roleID == "" && b.triage != nil && b.triage.Watches(in.ChannelID) {
			triageIn := in
			triageIn.Content = rest
			triageIn.DirectMention = true
			b.triage.Submit(triageIn)
		}
		return
	}
	if !strings.HasPrefix(content, b.prefix) && b.triage != nil && b.triage.Watches(in.ChannelID) {
		if b.ownID != "" && in.ReplyToAuthorID == b.ownID {
			in.ReplyToBot = true
		}
		b.triage.Submit(in)
		return
	}
	if msg, ok := b.route(in, content); ok {
		b.reply(sender, in.ChannelID, msg)
		return
	}
	if msg, ok := b.faqAnswer(in, content); ok {
		b.reply(sender, in.ChannelID, msg)
		return
	}
	if !strings.HasPrefix(content, b.prefix) {
		return
	}
	rest := strings.TrimSpace(strings.TrimPrefix(content, b.prefix))
	args := strings.Fields(rest)
	// Unknown "!pakka <text>" in a support channel is a support question:
	// route it like plain chat, independent of command-channel gating.
	if len(args) > 0 && !isCommand(args[0]) {
		if msg, ok := b.routeText(in, rest); ok {
			b.reply(sender, in.ChannelID, msg)
			return
		}
	}
	// Command channels gate prefixed commands only; support routing
	// stays independent so it keeps working in its own channels.
	if len(b.channels) > 0 && !b.channels[in.ChannelID] {
		return
	}
	if len(args) == 0 {
		b.reply(sender, in.ChannelID, usage(b.prefix))
		return
	}
	b.runCommand(ctx, sender, in, args)
}

// stripMention removes a leading @pakka mention; ok=false when absent.
// roleID is set for role mentions (<@&id>), which handleMention verifies
// against the bot's own roles — anyone else's role mention is not ours.
func (b *Bot) stripMention(content string) (rest, roleID string, ok bool) {
	if b.ownID == "" {
		return "", "", false
	}
	for _, prefix := range []string{"<@" + b.ownID + ">", "<@!" + b.ownID + ">"} {
		if r, found := strings.CutPrefix(content, prefix); found {
			return strings.TrimSpace(r), "", true
		}
	}
	if r, found := strings.CutPrefix(content, "<@&"); found {
		if id, tail, ok := strings.Cut(r, ">"); ok && id != "" {
			return strings.TrimSpace(tail), id, true
		}
	}
	return "", "", false
}

// canUsePrivilegedMention reports whether in satisfies the command-channel and
// moderator/owner gates for the privileged @pakka agent path.
func (b *Bot) canUsePrivilegedMention(in Incoming) bool {
	if len(b.channels) > 0 && !b.channels[in.ChannelID] {
		return false
	}
	return b.isStaff(in)
}

// handleMention answers a direct @pakka address: known commands run as-is,
// anything else becomes a live investigation of the message text.
func (b *Bot) handleMention(ctx context.Context, sender Sender, in Incoming, rest, roleID string) {
	if roleID != "" && !b.hasOwnRole(in.GuildID, roleID) {
		return
	}
	args := strings.Fields(rest)
	if len(args) == 0 && !hasImageAttachment(in.Attachments) && in.ReplyToMessageID == "" {
		b.reply(sender, in.ChannelID, usage(b.prefix))
		return
	}
	if len(args) > 0 && isCommand(args[0]) {
		b.runCommand(ctx, sender, in, args)
		return
	}
	if b.gate != nil {
		if msg, ok := b.gate(in.AuthorID); !ok {
			b.reply(sender, in.ChannelID, "<@"+in.AuthorID+"> "+msg)
			return
		}
	}
	b.runAgent(ctx, sender, in, strings.Join(args, " "))
}

// SetGate requires a linked, adult, notice-accepting OpenPak account (discordgate) before the model answers.
func (b *Bot) SetGate(g func(userID string) (string, bool)) { b.gate = g }

// SetAgentMonitor attaches the status monitor as an agent source.
func (b *Bot) SetAgentMonitor(m *Monitor) { b.agentMonitor = m }

// AgentMonitor returns the attached status monitor, if any.
func (b *Bot) AgentMonitor() *Monitor { return b.agentMonitor }

// SetAgentWatcher attaches the log watcher as an agent source.
func (b *Bot) SetAgentWatcher(w *LogWatcher) { b.agentWatcher = w }

// AgentWatcher returns the attached log watcher, if any.
func (b *Bot) AgentWatcher() *LogWatcher { return b.agentWatcher }

// SetEshopWatcher attaches the eShop watcher for the eshop status command.
func (b *Bot) SetEshopWatcher(w *eshop.Watcher) { b.eshopWatcher = w }

// runAgent answers free text with the moderator agent.
func (b *Bot) runAgent(ctx context.Context, sender Sender, in Incoming, question string) {
	if b.model == nil {
		b.reply(sender, in.ChannelID, "AI assistant is not enabled on this instance.")
		return
	}
	notice := Redacting(sender, b.redactExtra...)
	ag := &Agent{
		model: b.model, runner: b.runner, pub: b.publisher, sf: b.splatfest,
		monitor: b.agentMonitor, watcher: b.agentWatcher,
		poster: func(channel, message string) error {
			id, ok := b.staff[channel]
			if !ok || id == "" {
				return fmt.Errorf("unknown staff channel %q", channel)
			}
			_, err := notice.ChannelMessageSend(id, truncate(message))
			return err
		},
		log: b.log,
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	images := b.downloadMentionImages(ctx, in)
	question = strings.TrimSpace(question)
	if question == "" {
		if len(images) == 0 {
			b.reply(sender, in.ChannelID, usage(b.prefix))
			return
		}
		question = "Please examine the attached image(s) and help with what is shown."
	}
	answer, err := ag.RunWithImages(ctx, question, images)
	if err != nil {
		answer = "I couldn’t complete that request. Please try again later."
	}
	b.reply(sender, in.ChannelID, answer)
}

func (b *Bot) downloadMentionImages(ctx context.Context, in Incoming) []agy.Image {
	fetcher := b.imageFetcher
	if fetcher == nil {
		fetcher = NewDiscordImageFetcher(b.log)
	}
	candidates := filterViewableImageAttachments(in.Attachments)
	if in.ReplyToMessageID != "" && in.ReplyToAuthorID != b.ownID && len(candidates) < agy.MaxImagesPerCall && b.msgAttFetcher != nil {
		if atts, err := b.msgAttFetcher(in.ChannelID, in.ReplyToMessageID); err == nil {
			candidates = append(candidates, filterViewableImageAttachments(atts)...)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return fetcher.DownloadImages(ctx, candidates)
}

// runCommand dispatches one parsed command and replies.
func (b *Bot) runCommand(ctx context.Context, sender Sender, in Incoming, args []string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var out string
	switch args[0] {
	case "help":
		out = usage(b.prefix)
	case "network":
		out = b.cmdNetwork(ctx, in, args[1:])
	case "run":
		out = b.cmdRun(ctx, args[1:])
	case "investigate":
		if len(b.ops) > 0 && !b.ops[in.ChannelID] {
			out = "investigate is only available in ops channels"
		} else {
			out = b.cmdInvestigate(ctx, args[1:])
		}
	case "eshop":
		out = b.cmdEshop()
	case "shop":
		out = b.cmdShop(ctx, in, args[1:])
	case "splatfest":
		out = b.cmdSplatfest(ctx, in, args[1:])
	case "events":
		out = b.cmdEvents(ctx, in, args[1:])
	case "publish":
		out = b.cmdPublish(ctx, in, args[1:])
	case "mod":
		out = b.cmdMod(in, args[1:])
	case "tickets":
		out = b.cmdTickets(ctx, in, args[1:])
	case "help-forum":
		out = b.cmdHelpForum(ctx, in, args[1:])
	case "ack", "unack":
		if len(b.ops) > 0 && !b.ops[in.ChannelID] {
			out = args[0] + " is only available in ops channels"
		} else if !b.isStaff(in) {
			out = "alert controls are for staff only"
		} else if args[0] == "ack" {
			out = b.cmdAck(args[1:])
		} else {
			out = b.cmdUnack(args[1:])
		}
	default:
		out = fmt.Sprintf("unknown command %q (try `%s help`)", args[0], b.prefix)
	}
	b.reply(sender, in.ChannelID, out)
}

// route redirects out-of-scope support questions; false = handle normally.
func (b *Bot) route(in Incoming, content string) (string, bool) {
	if b.router == nil || strings.HasPrefix(content, b.prefix) {
		return "", false
	}
	return b.router.Route(in)
}

// faqAnswer answers an in-scope support question from the curated FAQ;
// false means stay silent for the humans.
func (b *Bot) faqAnswer(in Incoming, content string) (string, bool) {
	if b.faq == nil || strings.HasPrefix(content, b.prefix) {
		return "", false
	}
	if !b.router.Scoped(in.ChannelID) {
		return "", false
	}
	return b.faq.Answer(in)
}

// routeText classifies free text (e.g. after an unknown !pakka command)
// for support redirects. Unlike route it takes the text as given.
func (b *Bot) routeText(in Incoming, content string) (string, bool) {
	if b.router == nil || strings.TrimSpace(content) == "" {
		return "", false
	}
	cp := in
	cp.Content = content
	return b.router.Route(cp)
}

// isCommand reports whether name is a built-in command.
func isCommand(name string) bool {
	switch name {
	case "help", "network", "run", "investigate", "eshop", "shop", "splatfest", "events", "publish", "mod", "tickets", "help-forum", "ack", "unack":
		return true
	}
	return false
}

func usage(prefix string) string {
	return fmt.Sprintf("**Pakka** — connection diagnostics\n"+
		"`%s network <title-slug>` — game network counters (ops staff only)\n"+
		"`%s run [scenario] [fixture|live]` — run checks (default: all-pass fixture)\n"+
		"`%s investigate [fixture [scenario]|live] <symptoms>` — diagnose a problem (ops channels only)\n"+
		"`%s eshop` — eShop update watch status\n"+
		"`%s shop [console]` — shop status for every console (staff: sync, pause, retire, broken, runs)\n"+
		"`%s splatfest [status] [s1|s2|s3]` — Splatfest status across S1/S2/S3 (staff: results, dry-run, propose, approve, reject, poll, cancel)\n"+
		"`%s events [status] [kind]` — Live events status across S3/MK8/MK8D/ARMS/SV/T99 (staff: reward, approve, reject, poll, cancel)\n"+
		"`%s publish list|show|approve|reject` — publishing review queue (staff only)\n"+
		"`%s mod list|show|dismiss|silence|kick|ban` — chat moderation review queue (staff only)\n"+
		"`%s tickets panel|setup-tags|list` — unified Discord + website support tickets (staff only)\n"+
		"`%s help-forum status|sync|add` — Community Help forum problem catalog & sync (staff only)\n"+
		"`%s ack|unack [service] [duration]` — staff can silence DOWN alerts (default 1h); bare `ack` lists",
		prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix)
}

// cmdRun executes a diagnostic suite: `run [scenario] [fixture|live]`.
func (b *Bot) cmdRun(ctx context.Context, args []string) string {
	scenario, mode := "all-pass", diagnostics.ModeFixture
	for _, a := range args {
		if a == string(diagnostics.ModeFixture) || a == string(diagnostics.ModeLive) {
			mode = diagnostics.Mode(a)
			continue
		}
		scenario = a
	}
	run, err := b.runner.Run(ctx, mode, scenario, nil)
	if err != nil {
		return "run failed: " + err.Error()
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "**run** %s/%s\n", run.Mode, run.Scenario)
	for _, r := range run.Results {
		fmt.Fprintf(&sb, "`%s` %s — %s\n", r.CheckID, r.Outcome, r.Summary)
	}
	return sb.String()
}

// cmdInvestigate diagnoses symptoms: `investigate [fixture [scenario]|live] <symptoms>`.
func (b *Bot) cmdInvestigate(ctx context.Context, args []string) string {
	mode, scenario, rest := diagnostics.ModeFixture, "all-pass", args
	if len(rest) > 0 && rest[0] == string(diagnostics.ModeLive) {
		mode, rest = diagnostics.ModeLive, rest[1:]
	} else if len(rest) > 0 && rest[0] == string(diagnostics.ModeFixture) {
		rest = rest[1:]
		if len(rest) > 0 {
			if _, ok := investigate.ScriptFor(rest[0]); ok {
				scenario, rest = rest[0], rest[1:]
			}
		}
	}
	symptoms := strings.Join(rest, " ")
	if symptoms == "" {
		symptoms = "unspecified connection problem"
	}
	var model investigate.Model
	switch mode {
	case diagnostics.ModeFixture:
		script, ok := investigate.ScriptFor(scenario)
		if !ok {
			return fmt.Sprintf("unknown scenario %q", scenario)
		}
		model = script
	case diagnostics.ModeLive:
		if b.model == nil {
			return "AI assistant is not enabled on this instance."
		}
		model = b.model
	}
	finding, results, err := b.investigator.Run(ctx, model, symptoms)
	if err != nil {
		return "investigation failed: " + err.Error()
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "**%s** — %s\n", finding.Diagnosis, finding.Summary)
	if len(finding.Evidence) > 0 {
		fmt.Fprintf(&sb, "evidence: `%s`\n", strings.Join(finding.Evidence, "`, `"))
	}
	if finding.RecommendedNext != "" {
		fmt.Fprintf(&sb, "next: %s\n", finding.RecommendedNext)
	}
	for _, r := range results {
		fmt.Fprintf(&sb, "`%s` %s\n", r.CheckID, r.Outcome)
	}
	return sb.String()
}

// cmdEshop reports the eShop update watch status.
func (b *Bot) cmdEshop() string {
	if b.eshopWatcher == nil {
		return "eShop watcher not configured"
	}
	snap := b.eshopWatcher.Snapshot()
	var sb strings.Builder
	fmt.Fprintf(&sb, "**eShop watch** — %d tracked, %d behind upstream", snap.Watched, snap.Behind)
	if snap.CatalogDown {
		fmt.Fprintf(&sb, "\ncatalog unreachable: %s", snap.LastErr)
	} else if !snap.LastPoll.IsZero() {
		fmt.Fprintf(&sb, "; last poll %s ago", time.Since(snap.LastPoll).Round(time.Second))
	} else {
		sb.WriteString("; no poll yet")
	}
	for _, behind := range snap.BehindTitles {
		served := behind.Served
		if served == "" {
			served = "Switch homebrew"
		}
		fmt.Fprintf(&sb, "\n`%s` %s → %s", behind.Name, served, behind.Latest)
	}
	if !snap.TriggerSet {
		sb.WriteString("\nsync: not configured (hourly timer covers drift)")
	} else if snap.Trigger.Running {
		fmt.Fprintf(&sb, "\nsync: running since %s", snap.Trigger.LastStart.Format(time.RFC3339))
	} else if snap.Trigger.LastStart.IsZero() {
		sb.WriteString("\nsync: idle, no run yet")
	} else {
		result := "failed"
		if snap.Trigger.LastOK {
			result = "ok"
		}
		fmt.Fprintf(&sb, "\nsync: last run %s (%s)", result, snap.Trigger.LastInfo)
	}
	return sb.String()
}

// cmdAck silences a target's DOWN alerts: `ack [name] [duration]`.
func (b *Bot) cmdAck(args []string) string {
	if b.agentMonitor == nil {
		return "status monitor not configured"
	}
	if len(args) == 0 {
		acks := b.agentMonitor.Acks()
		if len(acks) == 0 {
			return "nothing acked"
		}
		names := make([]string, 0, len(acks))
		for name := range acks {
			names = append(names, name)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, name := range names {
			parts = append(parts, fmt.Sprintf("**%s** (%s left)", name, fmtDowntime(time.Until(acks[name]))))
		}
		return "acked: " + strings.Join(parts, ", ")
	}
	ttl := time.Hour
	if len(args) > 1 {
		d, err := time.ParseDuration(args[1])
		if err != nil || d <= 0 {
			return fmt.Sprintf("bad duration %q (try 30m, 2h)", args[1])
		}
		ttl = d
	}
	matched, ok := b.agentMonitor.Ack(args[0], ttl)
	if !ok {
		return fmt.Sprintf("unknown target %q", args[0])
	}
	return fmt.Sprintf("acked **%s** for %s", matched, fmtDowntime(ttl))
}

// cmdUnack lifts a target's ack.
func (b *Bot) cmdUnack(args []string) string {
	if b.agentMonitor == nil {
		return "status monitor not configured"
	}
	if len(args) == 0 {
		return fmt.Sprintf("usage: `%s unack <service>`", b.prefix)
	}
	if !b.agentMonitor.Unack(args[0]) {
		return fmt.Sprintf("nothing acked for %q", args[0])
	}
	return fmt.Sprintf("unacked **%s**", args[0])
}

func (b *Bot) reply(sender Sender, channelID, content string) {
	content = truncate(RedactWith(content, b.redactExtra))
	if _, err := sender.ChannelMessageSend(channelID, content, discordgo.WithContext(context.Background())); err != nil {
		b.log.Error("discord reply failed", "err", err)
	}
}

// RedactingSender wraps the session so monitor, welcomer, and log-watcher
// announcements are redacted before send.
func (b *Bot) RedactingSender() Sender {
	return Redacting(b.session, b.redactExtra...)
}

// NewsRedactingSender returns a redacting Sender that also auto-publishes
// (crossposts) messages sent to newsChannel (Discord News channel, type 5).
func (b *Bot) NewsRedactingSender(newsChannel string) Sender {
	return AutoCrosspost(b.RedactingSender(), b.session, newsChannel, func(err error) {
		if b.log != nil {
			b.log.Warn("discord news crosspost failed", "channel", newsChannel, "err", err)
		}
	})
}

// truncate caps output at Discord's message limit (rune-safe).
func truncate(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxMessage {
		return s
	}
	return string(runes[:maxMessage-14]) + "\n…(truncated)"
}
