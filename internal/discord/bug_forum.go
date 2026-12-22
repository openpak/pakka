package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/bwmarrin/discordgo"
)

type bugForum struct{ guild, parent, root, key string }

func (in Incoming) scopeID() string {
	if in.supportParent != "" {
		return in.supportParent
	}
	return in.ChannelID
}

func (f *bugForum) matches(c *discordgo.Channel) bool {
	return f != nil && c != nil && c.Type == discordgo.ChannelTypeGuildPublicThread && c.GuildID == f.guild && c.ParentID == f.parent
}

func (b *Bot) supportThread(in Incoming) *discordgo.Channel {
	helpEnabled := b.session != nil && b.publicSupport && in.GuildID == b.staffGuild && b.triage != nil
	if !helpEnabled && (b.bugs == nil || in.GuildID != b.bugs.guild) && (b.ideas == nil || in.GuildID != b.ideas.guild) || in.ChannelID == "" {
		return nil
	}
	c, err := b.session.State.Channel(in.ChannelID)
	if err != nil { // The starter message can arrive before THREAD_CREATE.
		c, err = b.session.Channel(in.ChannelID)
		if err != nil {
			return nil
		}
	}
	if c != nil {
		b.session.State.RLock()
		snapshot := *c
		b.session.State.RUnlock()
		c = &snapshot
	}
	if helpEnabled && c != nil && c.Type == discordgo.ChannelTypeGuildPublicThread && c.GuildID == b.staffGuild && b.triage.ChannelKind(c.ParentID) == "help" {
		parent, err := b.session.State.Channel(c.ParentID)
		if err != nil {
			parent, err = b.session.Channel(c.ParentID)
		}
		if err == nil && parent != nil && parent.GuildID == b.staffGuild && parent.Type == discordgo.ChannelTypeGuildForum {
			return c
		}
		return nil
	}
	if !b.bugs.matches(c) && !b.ideas.matches(c) {
		return nil
	}
	return c
}

func tagID(forum *discordgo.Channel, name string) string {
	for _, t := range forum.AvailableTags {
		if t.Moderated && t.Name == name {
			return t.ID
		}
	}
	return ""
}

func tagged(c *discordgo.Channel, id string) bool {
	if id == "" || c == nil {
		return false
	}
	for _, v := range c.AppliedTags {
		if v == id {
			return true
		}
	}
	return false
}

func initialTags(forum, thread *discordgo.Channel) []string {
	id := tagID(forum, "New")
	if id == "" || len(thread.AppliedTags) >= 5 {
		return nil
	}
	for _, t := range forum.AvailableTags {
		if t.Moderated && tagged(thread, t.ID) {
			return nil
		}
	}
	return append(append([]string(nil), thread.AppliedTags...), id)
}

// Match only substantial, equivalent titles on older posts in this public forum.
func (f *bugForum) duplicate(thread *discordgo.Channel, active []*discordgo.Channel) string {
	normalize := func(s string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
	}
	title := normalize(thread.Name)
	if len([]rune(title)) < 12 || strings.Count(title, " ") < 2 {
		return ""
	}
	best := thread.ID
	for _, c := range active {
		if f.matches(c) && (len(c.ID) < len(best) || len(c.ID) == len(best) && c.ID < best) && normalize(c.Name) == title {
			best = c.ID
		}
	}
	if best == thread.ID {
		return ""
	}
	return best
}

func (f *bugForum) submit(ctx context.Context, in Incoming, title string) error {
	data, _ := json.Marshal(map[string]string{"guild_id": in.GuildID, "channel_id": in.ChannelID, "message_id": in.MessageID, "reporter_id": in.AuthorID, "reason": "Bug · " + title, "idempotency_key": "bug:" + in.ChannelID})
	return f.bridge(ctx, "reports", data, nil)
}
func (f *bugForum) bridge(ctx context.Context, route string, data []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(f.root, "/")+"/internal/discord/"+route, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("staff bridge status %d", res.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

func (b *Bot) startBug(ctx context.Context, c *discordgo.Channel, in Incoming) {
	text := "Thanks for reporting this! If you haven’t already, please add your device, version, steps to reproduce, and what you expected versus what happened. Keep private details out of screenshots."
	if list, err := b.session.GuildThreadsActive(in.GuildID); err == nil {
		if id := b.bugs.duplicate(c, list.Threads); id != "" {
			text += "\nPossible match: <#" + id + ">. If it’s the same issue, please add your details there."
		}
	}
	if _, err := b.session.ChannelMessageSendComplex(c.ID, &discordgo.MessageSend{Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		b.log.Warn("bug acknowledgement failed")
	}
	if forum, err := b.session.Channel(c.ParentID); err == nil {
		if tags := initialTags(forum, c); tags != nil {
			if _, err = b.session.ChannelEdit(c.ID, &discordgo.ChannelEdit{AppliedTags: &tags}); err != nil {
				b.log.Warn("bug tag update failed")
			}
		}
	}
	if b.bugs.key != "" {
		for attempt := 0; attempt < 3; attempt++ {
			if b.bugs.submit(ctx, in, RedactWith(c.Name, b.redactExtra)) == nil {
				return
			}
			if attempt < 2 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second << attempt):
				}
			}
		}
		b.log.Warn("bug report submission failed", "thread", c.ID)
	}
}

func (b *Bot) onBugUpdate(s *discordgo.Session, e *discordgo.ThreadUpdate) {
	if e == nil || !b.bugs.matches(e.Channel) || !b.bugs.matches(e.BeforeUpdate) || e.OwnerID == "" || len(e.AppliedTags) == 0 {
		return
	}
	forum, err := s.State.Channel(e.ParentID)
	if err != nil {
		return
	}
	s.State.RLock()
	fixed := tagID(forum, "Fixed")
	s.State.RUnlock()
	if !tagged(e.Channel, fixed) || tagged(e.BeforeUpdate, fixed) {
		return
	}
	_, err = s.ChannelMessageSendComplex(e.ID, &discordgo.MessageSend{
		Content:         "<@" + e.OwnerID + "> Staff marked this bug as fixed. Please try again and let us know here if it still happens.",
		AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{e.OwnerID}},
	})
	if err != nil {
		b.log.Warn("bug fix notification failed", "thread", e.ID)
	}
}
