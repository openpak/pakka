package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/moderation"
)

const (
	modContextBeforeMax = 20
	modContextAfterMax  = 15
)

type modContextReader interface {
	ChannelMessages(channelID string, limit int, beforeID, afterID, aroundID string, options ...discordgo.RequestOption) ([]*discordgo.Message, error)
	ChannelMessage(channelID, messageID string, options ...discordgo.RequestOption) (*discordgo.Message, error)
}

// ModExecutor executes human-approved moderation actions on Discord.
// Separated from *discordgo.Session so tests run without network access.
type ModExecutor interface {
	Timeout(guildID, userID string, until time.Time) error
	Kick(guildID, userID, reason string) error
	Ban(guildID, userID, reason string) error
	PostReview(channelID, content string, components []discordgo.MessageComponent) (string, error)
	UpdateReview(channelID, messageID, content string, components []discordgo.MessageComponent) error
}

type sessionModExecutor struct {
	s      *discordgo.Session
	redact []string
}

func (e sessionModExecutor) Timeout(guildID, userID string, until time.Time) error {
	return e.s.GuildMemberTimeout(guildID, userID, &until)
}

func (e sessionModExecutor) Kick(guildID, userID, reason string) error {
	return e.s.GuildMemberDeleteWithReason(guildID, userID, reason)
}

func (e sessionModExecutor) Ban(guildID, userID, reason string) error {
	return e.s.GuildBanCreateWithReason(guildID, userID, reason, 0)
}

func (e sessionModExecutor) PostReview(channelID, content string, components []discordgo.MessageComponent) (string, error) {
	msg, err := e.s.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Content:         truncate(RedactWith(content, e.redact)),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Components:      components,
	})
	if err != nil {
		return "", err
	}
	return msg.ID, nil
}

func (e sessionModExecutor) UpdateReview(channelID, messageID, content string, components []discordgo.MessageComponent) error {
	text := truncate(RedactWith(content, e.redact))
	_, err := e.s.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:         channelID,
		ID:              messageID,
		Content:         &text,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Components:      &components,
	})
	return err
}

// SetModeration attaches the chat moderation service and its Discord review
// channel. channels optionally restricts which Discord channels are monitored
// (empty = all non-staff channels in allowed guilds).
func (b *Bot) SetModeration(svc *moderation.Service, reviewChannel string, channels []string) {
	b.mod = svc
	b.modReviewChannel = reviewChannel
	b.modChannels = toSet(channels)
	if b.modExec == nil && b.session != nil {
		b.modExec = sessionModExecutor{s: b.session, redact: b.redactExtra}
	}
	if b.modCtx == nil && b.session != nil {
		b.modCtx = b.session
	}
	if svc != nil {
		svc.SetContextFetcher(b.fetchModContext)
	}
	if svc != nil && reviewChannel != "" {
		svc.SetOnFlag(b.postModReview)
	}
}

func (b *Bot) fetchModContext(ctx context.Context, msg moderation.Message) (moderation.ContextWindow, error) {
	if msg.Source != "discord" || msg.RoomID == "" || msg.MessageID == "" || b.modCtx == nil {
		return moderation.ContextWindow{}, nil
	}
	raw, err := b.modCtx.ChannelMessages(msg.RoomID, 40, "", "", msg.MessageID, discordgo.WithContext(ctx))
	if err != nil {
		raw, err = b.modCtx.ChannelMessages(msg.RoomID, 25, msg.MessageID, "", "", discordgo.WithContext(ctx))
		if err != nil {
			return moderation.ContextWindow{}, err
		}
	}

	replyID := msg.ReplyToMessageID
	var refMsg *discordgo.Message
	var before, after []moderation.Message
	for _, m := range raw {
		if m == nil {
			continue
		}
		if m.ID == msg.MessageID {
			if replyID == "" && m.MessageReference != nil && (m.MessageReference.ChannelID == "" || m.MessageReference.ChannelID == msg.RoomID) {
				replyID = m.MessageReference.MessageID
				refMsg = m.ReferencedMessage
			}
			continue
		}
		converted, ok := b.discordToModMessage(msg.GuildID, msg.RoomID, m)
		if !ok {
			continue
		}
		cmp := compareModMessageOrder(converted.MessageID, converted.Timestamp, msg.MessageID, msg.Timestamp)
		switch {
		case cmp < 0:
			before = append(before, converted)
		case cmp > 0:
			after = append(after, converted)
		}
	}

	sortModMessages(before)
	sortModMessages(after)
	if len(before) > modContextBeforeMax {
		before = before[len(before)-modContextBeforeMax:]
	}
	if len(after) > modContextAfterMax {
		after = after[:modContextAfterMax]
	}

	var repliedTo *moderation.Message
	if replyID != "" {
		for i := range before {
			if before[i].MessageID == replyID {
				cp := before[i]
				repliedTo = &cp
				break
			}
		}
		if repliedTo == nil && refMsg != nil && (refMsg.ChannelID == "" || refMsg.ChannelID == msg.RoomID) {
			if rm, ok := b.discordToModMessage(msg.GuildID, msg.RoomID, refMsg); ok {
				repliedTo = &rm
			}
		}
		if repliedTo == nil {
			if fetched, rErr := b.modCtx.ChannelMessage(msg.RoomID, replyID, discordgo.WithContext(ctx)); rErr == nil && fetched != nil {
				if rm, ok := b.discordToModMessage(msg.GuildID, msg.RoomID, fetched); ok {
					repliedTo = &rm
				}
			}
		}
	}

	return moderation.ContextWindow{
		Before:    before,
		After:     after,
		RepliedTo: repliedTo,
	}, nil
}

func (b *Bot) discordToModMessage(guildID, roomID string, m *discordgo.Message) (moderation.Message, bool) {
	if m == nil {
		return moderation.Message{}, false
	}
	content := strings.TrimSpace(m.Content)
	attNames := attachmentNames(discordAttachments(m.Attachments))
	if content == "" && len(attNames) == 0 {
		return moderation.Message{}, false
	}
	var authorID, authorName string
	var authorBot bool
	if m.Author != nil {
		authorID = m.Author.ID
		authorName = m.Author.Username
		authorBot = m.Author.Bot || (b.ownID != "" && m.Author.ID == b.ownID)
	}
	ts := m.Timestamp.UTC()
	if ts.IsZero() && m.ID != "" {
		if parsed, err := discordgo.SnowflakeTimestamp(m.ID); err == nil {
			ts = parsed.UTC()
		}
	}
	var replyID, replyAuthorID string
	if m.MessageReference != nil && (m.MessageReference.ChannelID == "" || m.MessageReference.ChannelID == roomID) {
		replyID = m.MessageReference.MessageID
	}
	if m.ReferencedMessage != nil && m.ReferencedMessage.Author != nil {
		replyAuthorID = m.ReferencedMessage.Author.ID
	}
	return moderation.Message{
		Source:           "discord",
		GuildID:          guildID,
		RoomID:           roomID,
		MessageID:        m.ID,
		ReplyToMessageID: replyID,
		AuthorID:         authorID,
		AuthorName:       authorName,
		AuthorBot:        authorBot,
		BotChannelKind:   b.botChannelKind(roomID),
		TargetsBot:       !authorBot && b.targetsBot(content, replyAuthorID),
		Content:          content,
		Attachments:      attNames,
		Timestamp:        ts,
	}, true
}

func sortModMessages(msgs []moderation.Message) {
	sort.Slice(msgs, func(i, j int) bool {
		return compareModMessageOrder(msgs[i].MessageID, msgs[i].Timestamp, msgs[j].MessageID, msgs[j].Timestamp) < 0
	})
}

func compareModMessageOrder(aID string, aTS time.Time, bID string, bTS time.Time) int {
	if aU, aErr := strconv.ParseUint(aID, 10, 64); aErr == nil {
		if bU, bErr := strconv.ParseUint(bID, 10, 64); bErr == nil {
			if aU < bU {
				return -1
			}
			if aU > bU {
				return 1
			}
			return 0
		}
	}
	if !aTS.IsZero() && !bTS.IsZero() && !aTS.Equal(bTS) {
		if aTS.Before(bTS) {
			return -1
		}
		return 1
	}
	return strings.Compare(aID, bID)
}

// shouldMonitorChannel controls the normal moderation path. The opt-in
// all-channel mode separately screens excluded rooms for human review.
func (b *Bot) shouldMonitorChannel(channelID string) bool {
	if b.mod == nil || channelID == "" {
		return false
	}
	if channelID == b.modReviewChannel {
		return false
	}
	if b.tickets != nil && b.tickets.isKnownTicketChannel(channelID) {
		return false
	}
	for _, staffID := range b.staff {
		if staffID != "" && staffID == channelID {
			return false
		}
	}
	if len(b.modChannels) > 0 {
		return b.modChannels[channelID]
	}
	return true
}

func (b *Bot) postModReview(c moderation.Case) (string, string, error) {
	if b.modExec == nil || b.modReviewChannel == "" {
		return "", "", nil
	}
	if b.staffFeed.handles(b.modReviewChannel) {
		id, err := b.staffFeed.post("moderation", "", reviewSummary(c))
		return b.modReviewChannel, id, err
	}
	content := formatModReview(c)
	components := modReviewComponents(c)
	msgID, err := b.modExec.PostReview(b.modReviewChannel, content, components)
	if err != nil {
		return "", "", err
	}
	return b.modReviewChannel, msgID, nil
}

func reviewSummary(c moderation.Case) string {
	status := string(c.Status)
	if c.FirstApprover != "" && c.Status == moderation.StatusOpen {
		status = "awaiting second approval"
	}
	return fmt.Sprintf("Case %s · %s · %s · %s · %s", c.ID, c.Source, c.Severity, c.Category, status)
}

func (b *Bot) updateReview(c moderation.Case) {
	if b.staffFeed.handles(c.ReviewChannelID) {
		if _, err := b.staffFeed.post("moderation", c.ReviewMessageID, reviewSummary(c)); err != nil {
			b.log.Error("save review update", "err", err)
		}
		return
	}
	_ = b.modExec.UpdateReview(c.ReviewChannelID, c.ReviewMessageID, formatModReview(c), modReviewComponents(c))
}

func formatModReview(c moderation.Case) string {
	var sb strings.Builder
	badge := strings.ToUpper(string(c.Severity))
	fmt.Fprintf(&sb, ":shield: **Moderation review** `%s` · **%s** `%s`\n", c.ID, badge, c.Category)
	switch {
	case c.Source == "discord" && c.GuildID != "" && c.MessageID != "":
		fmt.Fprintf(&sb, "Source: discord (<#%s>) · User: <@%s> (`%s`)\nLink: https://discord.com/channels/%s/%s/%s\n",
			c.RoomID, c.AuthorID, c.AuthorID, c.GuildID, c.RoomID, c.MessageID)
	case c.Source == "discord":
		fmt.Fprintf(&sb, "Source: discord (<#%s>) · User: <@%s> (`%s`)\n", c.RoomID, c.AuthorID, c.AuthorID)
	default:
		room := c.RoomID
		if c.RoomName != "" {
			room = c.RoomName + " (" + c.RoomID + ")"
		}
		author := c.AuthorID
		if c.AuthorName != "" {
			author = c.AuthorName + " (" + c.AuthorID + ")"
		}
		fmt.Fprintf(&sb, "Source: `%s` · Room: `%s` · User: `%s`\n", c.Source, room, author)
	}
	fmt.Fprintf(&sb, "Reason: %s\n", c.Reason)
	confirmTag := "screener"
	if c.Confirmed {
		confirmTag = "confirmed by decision model"
	}
	fmt.Fprintf(&sb, "Suggested: **%s** (%s)\n", c.SuggestedAction, confirmTag)
	if c.Language != "" {
		fmt.Fprintf(&sb, "Lang: `%s`\n", c.Language)
	}
	if c.Deleted {
		sb.WriteString("Message: deleted automatically\n")
	}
	if c.Excerpt != "" {
		quoted := strings.ReplaceAll(c.Excerpt, "\n", "\n> ")
		fmt.Fprintf(&sb, "> %s\n", quoted)
	}
	if c.PolicyNote != "" {
		fmt.Fprintf(&sb, "**%s**\n", c.PolicyNote)
	}
	if c.FirstApprover != "" {
		fmt.Fprintf(&sb, "Ban requested by %s. A different moderator must confirm.\n", c.FirstApprover)
	}
	if c.Status == moderation.StatusOpen && c.Strike {
		fmt.Fprintf(&sb, "**%s**\n", c.ResolutionNote)
	}
	if c.Status != moderation.StatusOpen {
		actor := "<@" + c.ResolvedBy + ">"
		if c.ResolvedBy == "Pakka" {
			actor = "Pakka"
		}
		line := fmt.Sprintf("\n**Resolved:** `%s` by %s", c.Status, actor)
		if c.ResolutionNote != "" {
			line += " — " + c.ResolutionNote
		}
		sb.WriteString(line)
	} else if c.Source == "discord" && c.GuildID != "" {
		fmt.Fprintf(&sb, "Actions: buttons below or `!pakka mod dismiss|silence|kick|ban %s [duration] [reason]`", c.ID)
	} else {
		fmt.Fprintf(&sb, "Actions: `!pakka mod dismiss %s [reason]` (external chat: apply account action in admin panel)", c.ID)
	}
	return sb.String()
}

func modReviewComponents(c moderation.Case) []discordgo.MessageComponent {
	if c.Strike && c.Status != moderation.StatusReversed {
		label := "Reverse warning"
		switch c.Status {
		case moderation.StatusBanned:
			label = "Unban / reverse"
		case moderation.StatusSilenced:
			label = "Reverse timeout"
		}
		reverse := discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: label, Style: discordgo.SecondaryButton, CustomID: "pakka:mod:reverse:" + c.ID}}}
		if c.Status != moderation.StatusOpen {
			return []discordgo.MessageComponent{reverse}
		}
		base := c
		base.Strike = false
		base.SentAt = time.Time{}
		return append(modReviewComponents(base), reverse)
	}
	if c.Status != moderation.StatusOpen {
		return nil
	}
	row := []discordgo.MessageComponent{
		discordgo.Button{
			Label:    "Dismiss",
			Style:    discordgo.SecondaryButton,
			CustomID: "pakka:mod:dismiss:" + c.ID,
		},
	}
	if c.Source == "discord" && c.GuildID != "" && c.AuthorID != "" {
		row = append(row,
			discordgo.Button{
				Label:    "Silence 1h",
				Style:    discordgo.PrimaryButton,
				CustomID: "pakka:mod:silence1h:" + c.ID,
			},
			discordgo.Button{
				Label:    "Silence 24h",
				Style:    discordgo.PrimaryButton,
				CustomID: "pakka:mod:silence24h:" + c.ID,
			},
			discordgo.Button{
				Label:    "Kick",
				Style:    discordgo.DangerButton,
				CustomID: "pakka:mod:kick:" + c.ID,
			},
			discordgo.Button{
				Label:    "Ban",
				Style:    discordgo.DangerButton,
				CustomID: "pakka:mod:ban:" + c.ID,
			},
		)
	}
	rows := []discordgo.MessageComponent{discordgo.ActionsRow{Components: row}}
	if !c.SentAt.IsZero() {
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Warn", Style: discordgo.PrimaryButton, CustomID: "pakka:mod:warn:" + c.ID}}})
	}
	return rows
}

func (b *Bot) isMod(guildID, authorID string, roles []string) bool {
	if guildID == "" || authorID == "" || (len(b.guilds) > 0 && !b.guilds[guildID]) || (b.staffGuild != "" && b.staffGuild != guildID) {
		return false
	}
	return hasAnyRole(b.modRoles, roles) || b.isOwner(guildID, authorID)
}

func (b *Bot) onInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	if i == nil {
		return
	}
	if i.Type == discordgo.InteractionModalSubmit {
		if strings.HasPrefix(i.ModalSubmitData().CustomID, "pakka:ticket:") {
			b.handleTicketInteraction(s, i)
		}
		return
	}
	if i.Type != discordgo.InteractionMessageComponent {
		return
	}
	cid := i.MessageComponentData().CustomID
	if strings.HasPrefix(cid, "pakka:ticket:") {
		b.handleTicketInteraction(s, i)
		return
	}
	if strings.HasPrefix(cid, "pakka:triage:") {
		b.handleTriageInteraction(s, i, cid)
		return
	}
	if !strings.HasPrefix(cid, "pakka:mod:") {
		return
	}
	var authorID string
	var roles []string
	if i.Member != nil {
		if i.Member.User != nil {
			authorID = i.Member.User.ID
		}
		roles = i.Member.Roles
	} else if i.User != nil {
		authorID = i.User.ID
	}

	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{

			Flags: discordgo.MessageFlagsEphemeral,
		},
	})
	reply := b.HandleModButton(i.GuildID, authorID, roles, cid)
	_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &reply})
}

func (b *Bot) handleTriageInteraction(s *discordgo.Session, i *discordgo.InteractionCreate, cid string) {
	var authorID string
	var roles []string
	if i.Member != nil {
		if i.Member.User != nil {
			authorID = i.Member.User.ID
		}
		roles = i.Member.Roles
	} else if i.User != nil {
		authorID = i.User.ID
	}
	// Defer immediately because firing a T3 webhook does an outbound HTTPS POST.
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Flags: discordgo.MessageFlagsEphemeral,
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	reply := RedactWith(b.HandleTriageButton(ctx, i.GuildID, authorID, roles, cid), b.redactExtra)
	_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{
		Content: &reply,
	})
}

// HandleModButton executes a Discord review-card button click. Pure over
// ModExecutor for unit testing.
func (b *Bot) HandleModButton(guildID, authorID string, roles []string, customID string) string {
	if b.mod == nil {
		return "Moderation is not configured."
	}
	if !b.isMod(guildID, authorID, roles) {
		return "Only moderators can act on moderation flags."
	}
	parts := strings.Split(customID, ":")
	if len(parts) != 4 || parts[0] != "pakka" || parts[1] != "mod" {
		return "Unknown moderation action."
	}
	action, id := parts[2], parts[3]
	if c, ok := b.mod.Get(id); ok && c.GuildID != "" && c.GuildID != guildID {
		return "Wrong server."
	}
	switch action {
	case "warn", "reverse":
		return b.execModAction(id, action, 0, authorID, "")
	case "dismiss":
		return b.execModAction(id, "dismiss", 0, authorID, "dismissed via button")
	case "silence1h":
		return b.execModAction(id, "silence", time.Hour, authorID, "silenced 1h via button")
	case "silence24h":
		return b.execModAction(id, "silence", 24*time.Hour, authorID, "silenced 24h via button")
	case "kick":
		return b.execModAction(id, "kick", 0, authorID, "kicked via button")
	case "ban":
		return b.execModAction(id, "ban", 0, authorID, "banned via button")
	default:
		return "Unknown moderation action."
	}
}

// cmdMod handles `!pakka mod list|show|dismiss|silence|kick|ban ...`.
func (b *Bot) cmdMod(in Incoming, args []string) string {
	if b.mod == nil {
		return "moderation is not configured"
	}
	if !b.isMod(in.GuildID, in.AuthorID, in.Roles) {
		return "moderation commands are staff only"
	}
	if len(args) == 0 {
		return "usage: `mod list | show <id> | warn <id> | reverse <id> | dismiss <id> [reason] | silence <id> [duration] [reason] | kick <id> [reason] | ban <id> [reason]`"
	}
	if len(args) > 1 {
		if c, ok := b.mod.Get(args[1]); ok && c.GuildID != "" && c.GuildID != in.GuildID {
			return "Wrong server."
		}
	}
	switch args[0] {
	case "warn", "reverse":
		if len(args) != 2 {
			return "Specify a case ID."
		}
		return b.execModAction(args[1], args[0], 0, in.AuthorID, "")
	case "list":
		cases := b.mod.ListForGuild(in.GuildID, true, 10)
		if len(cases) == 0 {
			return "no open moderation cases"
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "**Open moderation cases** (%d)\n", len(cases))
		for _, c := range cases {
			fmt.Fprintf(&sb, "`%s` [%s/%s] %s user=`%s` suggested=%s — %s\n",
				c.ID, c.Severity, c.Category, c.Source, c.AuthorID, c.SuggestedAction, c.Reason)
		}
		return sb.String()
	case "show":
		if len(args) < 2 {
			return "usage: `mod show <id>`"
		}
		c, ok := b.mod.Get(args[1])
		if !ok {
			return fmt.Sprintf("unknown case `%s`", args[1])
		}
		return formatModReview(c)
	case "dismiss":
		if len(args) < 2 {
			return "usage: `mod dismiss <id> [reason]`"
		}
		return b.execModAction(args[1], "dismiss", 0, in.AuthorID, strings.Join(args[2:], " "))
	case "silence":
		if len(args) < 2 {
			return "usage: `mod silence <id> [duration] [reason]`"
		}
		dur := time.Hour
		reasonArgs := args[2:]
		if len(reasonArgs) > 0 {
			if parsed, ok := parseModDuration(reasonArgs[0]); ok {
				dur = parsed
				reasonArgs = reasonArgs[1:]
			}
		}
		if dur > 28*24*time.Hour {
			dur = 28 * 24 * time.Hour // Discord maximum timeout
		}
		return b.execModAction(args[1], "silence", dur, in.AuthorID, strings.Join(reasonArgs, " "))
	case "kick":
		if len(args) < 2 {
			return "usage: `mod kick <id> [reason]`"
		}
		return b.execModAction(args[1], "kick", 0, in.AuthorID, strings.Join(args[2:], " "))
	case "ban":
		if len(args) < 2 {
			return "usage: `mod ban <id> [reason]`"
		}
		return b.execModAction(args[1], "ban", 0, in.AuthorID, strings.Join(args[2:], " "))
	default:
		return fmt.Sprintf("unknown mod subcommand %q", args[0])
	}
}

var (
	// ErrModInvalid indicates a malformed or disallowed moderation action.
	ErrModInvalid = errors.New("invalid moderation action")
	// ErrModConflict indicates the moderation case state or moderator gate rejected the action.
	ErrModConflict = errors.New("moderation conflict")
	// ErrModUnavailable indicates Discord moderation execution is unavailable.
	ErrModUnavailable = errors.New("moderation executor unavailable")
)

// ResolveRoomName looks up a human-readable Discord channel name from gateway state.
func (b *Bot) ResolveRoomName(source, roomID string) string {
	if b == nil || source != "discord" || roomID == "" || b.session == nil || b.session.State == nil {
		return ""
	}
	ch, err := b.session.State.Channel(roomID)
	if err != nil || ch == nil {
		return ""
	}
	return strings.TrimSpace(ch.Name)
}

// ParseModDuration parses durations like "1h", "24h", or "7d".
func ParseModDuration(s string) (time.Duration, bool) {
	return parseModDuration(s)
}

func (b *Bot) execModAction(id, action string, dur time.Duration, modID, reason string) string {
	_, msg, err := b.ActModeration(id, action, dur, modID, reason)
	if err != nil {
		if msg != "" {
			return msg
		}
		return err.Error()
	}
	return msg
}

// ActModeration executes a human moderator action on a case (shared by Discord
// commands, review-card buttons, and the authenticated Staff HTTP API).
func (b *Bot) ActModeration(id, action string, dur time.Duration, modID, reason string) (moderation.Case, string, error) {
	if b == nil || b.mod == nil {
		return moderation.Case{}, "moderation is not configured", ErrModUnavailable
	}
	b.modAction.Lock()
	defer b.modAction.Unlock()
	c, ok := b.mod.Get(id)
	if !ok {
		return moderation.Case{}, fmt.Sprintf("unknown case `%s`", id), moderation.ErrNotFound
	}
	if action == "ban" && c.Source != "discord" {
		return c, "External chat requires staff action in its own service.", ErrModInvalid
	}
	if action == "warn" || action == "reverse" || (action == "ban" && c.Status == moderation.StatusOpen && c.FirstApprover == "") {
		reviewAction := action
		if reviewAction == "ban" {
			reviewAction = "approve"
		}
		updated, err := b.mod.Review(id, reviewAction, modID)
		if err != nil {
			if errors.Is(err, moderation.ErrNotFound) {
				return c, err.Error(), moderation.ErrNotFound
			}
			return c, err.Error(), fmt.Errorf("%w: %s", ErrModConflict, err.Error())
		}
		if b.modExec != nil && updated.ReviewMessageID != "" {
			b.updateReview(updated)
		}
		if reviewAction == "approve" {
			return updated, "Ban requested. A second moderator must confirm.", nil
		}
		return updated, updated.ResolutionNote, nil
	}
	if action == "ban" && c.FirstApprover == modID {
		return c, "A different moderator must confirm this ban.", fmt.Errorf("%w: a different moderator must confirm this ban", ErrModConflict)
	}
	if c.Status != moderation.StatusOpen {
		msg := fmt.Sprintf("case `%s` is already `%s`", c.ID, c.Status)
		return c, msg, fmt.Errorf("%w: %s", moderation.ErrAlreadyResolved, msg)
	}
	reason = strings.TrimSpace(reason)
	auditReason := fmt.Sprintf("Pakka mod %s by %s", c.ID, modID)
	if reason != "" {
		auditReason += ": " + reason
	}

	var status moderation.CaseStatus
	var note string
	switch action {
	case "dismiss":
		status = moderation.StatusDismissed
		note = reason
	case "silence":
		if c.Source != "discord" || c.GuildID == "" || c.AuthorID == "" {
			msg := fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
			return c, msg, ErrModInvalid
		}
		if b.modExec == nil {
			return c, "Discord moderation executor unavailable", ErrModUnavailable
		}
		if dur <= 0 {
			dur = time.Hour
		}
		if dur > 28*24*time.Hour {
			dur = 28 * 24 * time.Hour
		}
		if err := b.modExec.Timeout(c.GuildID, c.AuthorID, time.Now().UTC().Add(dur)); err != nil {
			msg := fmt.Sprintf("silence failed for `%s`: %s", c.ID, err)
			return c, msg, fmt.Errorf("%w: %v", ErrModUnavailable, err)
		}
		status = moderation.StatusSilenced
		note = fmt.Sprintf("silenced for %s", dur)
		if reason != "" {
			note += " — " + reason
		}
	case "kick":
		if c.Source != "discord" || c.GuildID == "" || c.AuthorID == "" {
			msg := fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
			return c, msg, ErrModInvalid
		}
		if b.modExec == nil {
			return c, "Discord moderation executor unavailable", ErrModUnavailable
		}
		if err := b.modExec.Kick(c.GuildID, c.AuthorID, auditReason); err != nil {
			msg := fmt.Sprintf("kick failed for `%s`: %s", c.ID, err)
			return c, msg, fmt.Errorf("%w: %v", ErrModUnavailable, err)
		}
		status = moderation.StatusKicked
		note = reason
	case "ban":
		if c.Source != "discord" || c.GuildID == "" || c.AuthorID == "" {
			msg := fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
			return c, msg, ErrModInvalid
		}
		if b.modExec == nil {
			return c, "Discord moderation executor unavailable", ErrModUnavailable
		}
		if err := b.modExec.Ban(c.GuildID, c.AuthorID, auditReason); err != nil {
			msg := fmt.Sprintf("ban failed for `%s`: %s", c.ID, err)
			return c, msg, fmt.Errorf("%w: %v", ErrModUnavailable, err)
		}
		status = moderation.StatusBanned
		note = reason
	default:
		return c, "unknown moderation action", ErrModInvalid
	}

	resolved, err := b.mod.Resolve(c.ID, status, modID, note)
	if err != nil {
		msg := fmt.Sprintf("could not resolve `%s`: %s", c.ID, err)
		return c, msg, err
	}
	if b.modExec != nil && resolved.ReviewChannelID != "" && resolved.ReviewMessageID != "" {
		b.updateReview(resolved)
	}
	return resolved, fmt.Sprintf("case `%s` marked **%s**", resolved.ID, resolved.Status), nil
}

func parseModDuration(s string) (time.Duration, bool) {
	if strings.HasSuffix(s, "d") {
		var days int
		if _, err := fmt.Sscanf(strings.TrimSuffix(s, "d"), "%d", &days); err == nil && days > 0 {
			return time.Duration(days) * 24 * time.Hour, true
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, false
	}
	return d, true
}
