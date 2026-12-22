package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/bwmarrin/discordgo"
)

type idea struct {
	Guild     string `json:"guild"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Votes     int    `json:"votes"`
	Status    string `json:"status"`
	Revision  int64  `json:"revision"`
	Delivered int64  `json:"delivered"`
	Target    string `json:"target"`
}

func (b *Bot) sendIdea(ctx context.Context, a idea, out any) error {
	a.Guild = b.ideas.guild
	data, _ := json.Marshal(a)
	return b.ideas.bridge(ctx, "suggestions", data, out)
}

func votes(m *discordgo.Message) int {
	for _, r := range m.Reactions {
		if r != nil && r.Emoji != nil && r.Emoji.Name == "👍" {
			n := r.Count
			if r.Me && n > 0 {
				n--
			}
			return n
		}
	}
	return 0
}

func ideaStatus(forum, c *discordgo.Channel) string {
	for _, t := range forum.AvailableTags {
		if t.Moderated && tagged(c, t.ID) {
			return t.Name
		}
	}
	return "New"
}

func (b *Bot) importIdea(ctx context.Context, forum, c *discordgo.Channel) error {
	m, err := b.session.ChannelMessage(c.ID, c.ID)
	if err != nil {
		return err
	}
	return b.sendIdea(ctx, idea{ID: c.ID, Title: RedactWith(c.Name, b.redactExtra), Status: ideaStatus(forum, c), Votes: votes(m)}, nil)
}

func (b *Bot) handleSuggestion(ctx context.Context, c *discordgo.Channel, in Incoming) {
	starter := in.MessageID == c.ID
	if !starter && (b.ownID == "" || (in.ReplyToAuthorID != b.ownID && !strings.Contains(in.Content, "<@"+b.ownID+">") && !strings.Contains(in.Content, "<@!"+b.ownID+">"))) {
		return
	}
	if !starter && !b.redirects.allow(in) {
		return
	}
	text := "Thanks for the suggestion! What would change for players? If you can, add an example. Vote with 👍 on the original post to show your support."
	if starter {
		if list, err := b.session.GuildThreadsActive(c.GuildID); err == nil {
			if match := b.ideas.similarIdea(c, list.Threads); match != "" {
				text += "\nThis may be related to <#" + match + ">. If it’s the same idea, please vote on the original post."
			}
		}
	} else {
		forum, err := b.session.Channel(c.ParentID)
		if err != nil {
			return
		}
		text = "This suggestion is tagged **" + ideaStatus(forum, c) + "**. Vote with 👍 on the first post, or add an example here. I’ll share updates in this thread when staff review it."
	}
	if _, err := b.session.ChannelMessageSendComplex(c.ID, &discordgo.MessageSend{Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		b.log.Warn("suggestion reply failed", "thread", c.ID)
	}
	if !starter {
		return
	}
	if err := b.session.MessageReactionAdd(c.ID, c.ID, "👍"); err != nil {
		b.log.Warn("suggestion reaction failed", "thread", c.ID)
	}
	forum, err := b.session.Channel(c.ParentID)
	if err != nil {
		return
	}
	if tags := initialTags(forum, c); tags != nil {
		if _, err = b.session.ChannelEdit(c.ID, &discordgo.ChannelEdit{AppliedTags: &tags}); err != nil {
			b.log.Warn("suggestion tag failed", "thread", c.ID)
		}
	}
	if b.ideas.key != "" && b.importIdea(ctx, forum, c) != nil {
		b.log.Warn("suggestion queued for next sync", "thread", c.ID)
	}
}

func statusTags(forum, c *discordgo.Channel, status string) []string {
	id := tagID(forum, status)
	if id == "" {
		return nil
	}
	var tags []string
	for _, v := range c.AppliedTags {
		managed := false
		for _, t := range forum.AvailableTags {
			if t.Moderated && t.ID == v {
				managed = true
				break
			}
		}
		if !managed {
			tags = append(tags, v)
		}
	}
	if len(tags) >= 5 {
		return nil
	}
	return append(tags, id)
}

func (b *Bot) deliverIdea(ctx context.Context, forum *discordgo.Channel, a idea) error {
	c, err := b.session.Channel(a.ID)
	if err != nil {
		return err
	}
	if !b.ideas.matches(c) || c.OwnerID == "" || tagID(forum, a.Status) == "" {
		return fmt.Errorf("unavailable post or status")
	}
	text := fmt.Sprintf("<@%s> Staff updated this suggestion to **%s**.", c.OwnerID, a.Status)
	if a.Target != "" {
		target, err := b.session.Channel(a.Target)
		if err != nil || !b.ideas.matches(target) {
			return fmt.Errorf("invalid duplicate target")
		}
		text += " Follow the original idea here: <#" + target.ID + ">."
	}
	text += fmt.Sprintf("\n-# Suggestion update %d", a.Revision)
	if tags := statusTags(forum, c, a.Status); tags != nil && !tagged(c, tagID(forum, a.Status)) {
		if _, err = b.session.ChannelEdit(c.ID, &discordgo.ChannelEdit{AppliedTags: &tags}); err != nil {
			return err
		}
	}
	// A failed receipt can be retried without repeating the author's mention.
	messages, err := b.session.ChannelMessages(c.ID, 25, "", "", "")
	if err != nil {
		return err
	}
	sent := false
	for _, m := range messages {
		if m.Author != nil && m.Author.ID == b.ownID && m.Content == text {
			sent = true
			break
		}
	}
	if !sent {
		if _, err = b.session.ChannelMessageSendComplex(c.ID, &discordgo.MessageSend{Content: text, AllowedMentions: &discordgo.MessageAllowedMentions{Users: []string{c.OwnerID}}}); err != nil {
			return err
		}
	}
	return b.sendIdea(ctx, idea{ID: a.ID, Delivered: a.Revision}, nil)
}

func (b *Bot) RunSuggestions(ctx context.Context) {
	if b.ideas == nil || b.ideas.key == "" {
		return
	}
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	var next time.Time
	for {
		if err := b.syncSuggestions(ctx, &next); err != nil {
			b.log.Warn("suggestions sync failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (b *Bot) syncSuggestions(ctx context.Context, next *time.Time) error {
	forum, err := b.session.Channel(b.ideas.parent)
	if err != nil || forum.GuildID != b.ideas.guild || forum.Type != discordgo.ChannelTypeGuildForum {
		return fmt.Errorf("invalid suggestions forum")
	}
	if time.Now().After(*next) {
		list, err := b.session.GuildThreadsActive(b.ideas.guild)
		if err != nil {
			return err
		}
		count := 0
		for _, c := range list.Threads {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !b.ideas.matches(c) {
				continue
			}
			if err := b.importIdea(ctx, forum, c); err != nil {
				b.log.Warn("suggestion import failed", "thread", c.ID)
				continue
			}
			count++
		}
		b.log.Info("suggestions synced", "posts", count)
		*next = time.Now().Add(5 * time.Minute)
	}
	var queue struct {
		Ideas []idea `json:"ideas"`
	}
	if err = b.sendIdea(ctx, idea{}, &queue); err != nil {
		return err
	}
	for _, a := range queue.Ideas {
		if err := b.deliverIdea(ctx, forum, a); err != nil {
			b.log.Warn("suggestion delivery failed", "thread", a.ID)
		}
	}
	return nil
}

// Compare public titles only. Leave the merge decision to a reviewer.
func (f *bugForum) similarIdea(c *discordgo.Channel, active []*discordgo.Channel) string {
	if exact := f.duplicate(c, active); exact != "" {
		return exact
	}
	words := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsNumber(r) && !unicode.IsLetter(r) }) {
			switch w {
			case "a", "and", "the", "for", "in", "to", "on", "please", "add", "support", "openpak":
				continue
			}
			out[w] = true
		}
		return out
	}
	a := words(c.Name)
	best, score := "", 0.0
	for _, other := range active {
		if !f.matches(other) || len(other.ID) > len(c.ID) || len(other.ID) == len(c.ID) && other.ID >= c.ID {
			continue
		}
		b := words(other.Name)
		common := 0
		for w := range a {
			if b[w] {
				common++
			}
		}
		if common < 3 {
			continue
		}
		ratio := float64(common) / float64(len(a)+len(b)-common)
		if ratio >= 0.75 && ratio > score {
			best = other.ID
			score = ratio
		}
	}
	return best
}
