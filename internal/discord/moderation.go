package discord

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/moderation"
)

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
	if svc != nil && reviewChannel != "" {
		svc.SetOnFlag(b.postModReview)
	}
}

// shouldMonitorChannel reports whether messages in channelID should be
// submitted to the conversation monitor. Staff/alert/review channels are always
// excluded to prevent feedback loops.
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
	content := formatModReview(c)
	components := modReviewComponents(c)
	msgID, err := b.modExec.PostReview(b.modReviewChannel, content, components)
	if err != nil {
		return "", "", err
	}
	return b.modReviewChannel, msgID, nil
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
		if c.Status == moderation.StatusBanned {
			label = "Unban / reverse"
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

func (b *Bot) execModAction(id, action string, dur time.Duration, modID, reason string) string {
	b.modAction.Lock()
	defer b.modAction.Unlock()
	c, ok := b.mod.Get(id)
	if !ok {
		return fmt.Sprintf("unknown case `%s`", id)
	}
	if action == "ban" && c.Source != "discord" {
		return "External chat requires staff action in its own service."
	}
	if action == "warn" || action == "reverse" || (action == "ban" && c.Status == moderation.StatusOpen && c.FirstApprover == "") {
		if action == "ban" {
			action = "approve"
		}
		updated, err := b.mod.Review(id, action, modID)
		if err != nil {
			return err.Error()
		}
		if b.modExec != nil && updated.ReviewMessageID != "" {
			_ = b.modExec.UpdateReview(updated.ReviewChannelID, updated.ReviewMessageID, formatModReview(updated), modReviewComponents(updated))
		}
		if action == "approve" {
			return "Ban requested. A second moderator must confirm."
		}
		return updated.ResolutionNote
	}
	if action == "ban" && c.FirstApprover == modID {
		return "A different moderator must confirm this ban."
	}
	if c.Status != moderation.StatusOpen {
		return fmt.Sprintf("case `%s` is already `%s`", c.ID, c.Status)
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
			return fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
		}
		if b.modExec == nil {
			return "Discord moderation executor unavailable"
		}
		if err := b.modExec.Timeout(c.GuildID, c.AuthorID, time.Now().UTC().Add(dur)); err != nil {
			return fmt.Sprintf("silence failed for `%s`: %s", c.ID, err)
		}
		status = moderation.StatusSilenced
		note = fmt.Sprintf("silenced for %s", dur)
		if reason != "" {
			note += " — " + reason
		}
	case "kick":
		if c.Source != "discord" || c.GuildID == "" || c.AuthorID == "" {
			return fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
		}
		if b.modExec == nil {
			return "Discord moderation executor unavailable"
		}
		if err := b.modExec.Kick(c.GuildID, c.AuthorID, auditReason); err != nil {
			return fmt.Sprintf("kick failed for `%s`: %s", c.ID, err)
		}
		status = moderation.StatusKicked
		note = reason
	case "ban":
		if c.Source != "discord" || c.GuildID == "" || c.AuthorID == "" {
			return fmt.Sprintf("case `%s` is from `%s` (not a Discord guild member); apply action in the OpenPak admin panel and dismiss here", c.ID, c.Source)
		}
		if b.modExec == nil {
			return "Discord moderation executor unavailable"
		}
		if err := b.modExec.Ban(c.GuildID, c.AuthorID, auditReason); err != nil {
			return fmt.Sprintf("ban failed for `%s`: %s", c.ID, err)
		}
		status = moderation.StatusBanned
		note = reason
	default:
		return "unknown moderation action"
	}

	resolved, err := b.mod.Resolve(c.ID, status, modID, note)
	if err != nil {
		return fmt.Sprintf("could not resolve `%s`: %s", c.ID, err)
	}
	if b.modExec != nil && resolved.ReviewChannelID != "" && resolved.ReviewMessageID != "" {
		_ = b.modExec.UpdateReview(resolved.ReviewChannelID, resolved.ReviewMessageID, formatModReview(resolved), modReviewComponents(resolved))
	}
	return fmt.Sprintf("case `%s` marked **%s**", resolved.ID, resolved.Status)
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
