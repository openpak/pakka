package discord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	d "github.com/bwmarrin/discordgo"
)

const (
	helpOpen     = "Open"
	helpWaiting  = "Awaiting reply"
	helpSolved   = "Solved"
	helpStaff    = "Needs staff"
	helpInactive = "Inactive"
)

// Only whole, unambiguous owner replies count. Never infer success from thanks alone.
func ownerSignal(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	if strings.ContainsAny(text, "?？\n>") {
		return ""
	}
	text = strings.Trim(text, " !.,。！¡👍✅🙏")
	for _, thanks := range []string{"thanks", "thank you", "gracias", "obrigado", "obrigada", "merci", "danke", "grazie", "спасибо"} {
		text = strings.Trim(strings.TrimPrefix(strings.TrimSuffix(text, thanks), thanks), " !.,")
	}
	switch text {
	case "solved", "fixed", "it worked", "that worked", "it's fixed", "it works now", "works now", "problem solved", "ya funciona", "funcionó", "solucionado", "funcionou", "resolvido", "agora funciona", "gelöst", "es funktioniert", "ça marche", "résolu", "risolto", "funziona", "解決しました", "해결됐어요", "działa", "opgelost", "het werkt", "заработало", "решено":
		return helpSolved
	case "reopen", "still broken", "still not working", "it still doesn't work", "didn't work", "that didn't work", "not solved", "same issue", "no funciona", "sigue sin funcionar", "não funcionou", "ainda não funciona", "funktioniert nicht", "ça ne marche pas", "non funziona", "まだ直りません", "아직 안 돼요", "nie działa", "werkt niet", "не работает":
		return helpOpen
	case "needs staff", "need staff", "staff please", "necesito ayuda del equipo", "preciso de ajuda da equipe":
		return helpStaff
	}
	return ""
}

type helpStatuses struct {
	session *d.Session
	guild   string
	mu      sync.Mutex
}

func currentHelp(f, c *d.Channel) string {
	for _, name := range []string{helpSolved, helpStaff, helpInactive, helpWaiting, helpOpen} {
		if tagged(c, tagID(f, name)) {
			return name
		}
	}
	return ""
}

func nextHelp(current, event string) string {
	switch event {
	case "start":
		if current == "" {
			return helpOpen
		}
	case "activity":
		if current == helpInactive {
			return helpOpen
		}
	case "valid_help", "needs_info":
		if current == helpOpen || current == "" {
			return helpWaiting
		}
	case "needs_staff", "valid_bug":
		if current != helpSolved {
			return helpStaff
		}
	case helpInactive:
		if current == helpOpen || current == helpWaiting || current == "" {
			return helpInactive
		}
	case helpOpen:
		if current == helpWaiting {
			return helpStaff
		}
		if current != helpStaff {
			return helpOpen
		}
	case helpStaff, helpSolved:
		return event
	}
	return current
}

func replaceStatus(f, c *d.Channel, next string) []string {
	id := tagID(f, next)
	if id == "" {
		return nil
	}
	var tags []string
	for _, t := range c.AppliedTags {
		if t != tagID(f, helpOpen) && t != tagID(f, helpWaiting) && t != tagID(f, helpSolved) && t != tagID(f, helpStaff) && t != tagID(f, helpInactive) {
			tags = append(tags, t)
		}
	}
	if len(tags) >= 5 {
		return nil
	}
	tags = append(tags, id)
	if slices.Equal(tags, c.AppliedTags) {
		return nil
	}
	return tags
}

func quietWeek(c *d.Channel, now time.Time) bool {
	id := c.LastMessageID
	if id == "" {
		id = c.ID
	}
	t, err := d.SnowflakeTimestamp(id)
	return err == nil && now.Sub(t) >= 7*24*time.Hour
}

func (h *helpStatuses) update(ctx context.Context, parent, id, event string, now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	opt := d.WithContext(ctx)
	c, err := h.session.Channel(id, opt)
	if err != nil {
		return err
	}
	if c.GuildID != h.guild || c.ParentID != parent || c.Type != d.ChannelTypeGuildPublicThread || c.ThreadMetadata == nil || c.ThreadMetadata.Locked {
		return nil
	}
	if event == helpInactive && !quietWeek(c, now) {
		return nil
	}
	f, err := h.session.Channel(parent, opt)
	if err != nil {
		return err
	}
	if f.GuildID != h.guild || f.Type != d.ChannelTypeGuildForum {
		return nil
	}
	tags := replaceStatus(f, c, nextHelp(currentHelp(f, c), event))
	if tags == nil {
		return nil
	}
	patch := &d.ChannelEdit{AppliedTags: &tags}
	_, err = h.session.ChannelEdit(id, patch, opt)
	// Discord can reject tag edits to an archived post. Only retry that specific
	// error, and restore the archive state without posting a message.
	var rest *d.RESTError
	if c.ThreadMetadata.Archived && errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == 50083 {
		archived := false
		patch.Archived = &archived
		if _, err = h.session.ChannelEdit(id, patch, opt); err == nil {
			archived = true
			_, err = h.session.ChannelEdit(id, &d.ChannelEdit{Archived: &archived}, opt)
		}
	}
	return err
}

func (b *Bot) changeHelp(ctx context.Context, in Incoming, event string) {
	if b.statuses == nil || !in.helpOwner || in.supportParent == "" || b.triage.ChannelKind(in.supportParent) != "help" {
		return
	}
	if err := b.statuses.update(ctx, in.supportParent, in.ChannelID, event, time.Now()); err != nil {
		b.log.Warn("Help status update failed", "thread", in.ChannelID, "error_type", fmt.Sprintf("%T", err))
	}
}

func (b *Bot) RunHelpStatuses(ctx context.Context) {
	if b.statuses == nil {
		return
	}
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		for _, parent := range b.triage.HelpChannelIDs() {
			if err := b.statuses.sweep(ctx, parent, time.Now()); err != nil && ctx.Err() == nil {
				b.log.Warn("Help status scan failed", "forum", parent, "error_type", fmt.Sprintf("%T", err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (h *helpStatuses) sweep(ctx context.Context, parent string, now time.Time) error {
	opt := d.WithContext(ctx)
	f, err := h.session.Channel(parent, opt)
	if err != nil || f.Type != d.ChannelTypeGuildForum || f.GuildID != h.guild || tagID(f, helpInactive) == "" {
		return err
	}
	list, err := h.session.GuildThreadsActive(h.guild, opt)
	var before *time.Time
	active := true
	var first error
	for {
		if err != nil {
			return err
		}
		for _, c := range list.Threads {
			if c.ParentID != parent || c.ThreadMetadata == nil || c.ThreadMetadata.Locked || c.Type != d.ChannelTypeGuildPublicThread {
				continue
			}
			current := currentHelp(f, c)
			if nextHelp(current, helpInactive) != current && quietWeek(c, now) {
				if err := h.update(ctx, parent, c.ID, helpInactive, now); err != nil && first == nil {
					first = err
				}
			}
		}
		if !active {
			if !list.HasMore || len(list.Threads) == 0 {
				return first
			}
			last := list.Threads[len(list.Threads)-1].ThreadMetadata
			if last == nil || before != nil && !last.ArchiveTimestamp.Before(*before) {
				return first
			}
			before = &last.ArchiveTimestamp
		}
		active = false
		list, err = h.session.ThreadsArchived(parent, before, 100, opt)
	}
}
