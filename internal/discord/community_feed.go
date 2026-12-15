package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// Only the bot's own already-public announcements are eligible for the archive.
// No model, command, user identity or staff-channel fallback participates.
func (b *Bot) RunCommunityFeed(ctx context.Context, dir, channel string, log *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		check, cancel := context.WithTimeout(ctx, 35*time.Second)
		err := b.syncCommunityFeed(check, dir, channel)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Warn("Community announcement sync unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func publicNews(ch *discordgo.Channel, roles []*discordgo.Role) bool {
	if ch == nil || ch.Type != discordgo.ChannelTypeGuildNews || ch.GuildID == "" || ch.NSFW {
		return false
	}
	var view bool
	for _, r := range roles {
		if r.ID == ch.GuildID {
			view = r.Permissions&discordgo.PermissionViewChannel != 0
		}
	}
	for _, p := range ch.PermissionOverwrites {
		if p.ID == ch.GuildID {
			if p.Deny&discordgo.PermissionViewChannel != 0 {
				return false
			}
			if p.Allow&discordgo.PermissionViewChannel != 0 {
				return true
			}
		}
	}
	return view
}

func (b *Bot) syncCommunityFeed(ctx context.Context, dir, channel string) error {
	opt := discordgo.WithContext(ctx)
	ch, err := b.session.Channel(channel, opt)
	if err != nil {
		return err
	}
	roles, err := b.session.GuildRoles(ch.GuildID, opt)
	if err != nil {
		return err
	}
	if ch.ID != channel || !publicNews(ch, roles) {
		return errors.New("not a public announcement channel")
	}
	me, err := b.session.User("@me", opt)
	if err != nil {
		return err
	}
	messages, err := b.session.ChannelMessages(channel, 100, "", "", "", opt)
	if err != nil {
		return err
	}
	return writeCommunityFeed(ctx, dir, channel, me.ID, messages)
}

type feedItem struct {
	Title string    `json:"title"`
	Body  string    `json:"body"`
	Date  time.Time `json:"date"`
	Image string    `json:"image,omitempty"`
}
type feed struct {
	Items []feedItem      `json:"items"`
	Rules json.RawMessage `json:"rules,omitempty"`
}

func writeCommunityFeed(ctx context.Context, dir, channel, self string, messages []*discordgo.Message) error {
	// The reviewed baseline includes localized rules and previously curated posts.
	raw, err := os.ReadFile(filepath.Join(dir, "baseline.json"))
	if err != nil {
		return err
	}
	var base feed
	if err = json.Unmarshal(raw, &base); err != nil {
		return err
	}
	var cutoff time.Time
	for _, i := range base.Items {
		if i.Date.After(cutoff) {
			cutoff = i.Date
		}
	}
	var fresh []feedItem
	seen := map[string]bool{}
	for _, m := range messages {
		if m == nil || m.ID == "" || seen[m.ID] || m.ChannelID != channel || m.Author == nil || self == "" || m.Author.ID != self || m.WebhookID != "" || m.Type != discordgo.MessageTypeDefault || !m.Timestamp.After(cutoff) {
			continue
		}
		seen[m.ID] = true
		text := strings.TrimSpace(m.Content)
		if text == "" || strings.Contains(text, "<@") || strings.Contains(text, "<#") {
			continue
		}
		title, body, _ := strings.Cut(text, "\n")
		item := feedItem{Title: strings.Trim(title, " *#\r"), Body: strings.TrimSpace(body), Date: m.Timestamp.UTC()}
		for _, a := range m.Attachments {
			if image := archiveArt(ctx, dir, a); image != "" {
				item.Image = image
				break
			}
		}
		fresh = append(fresh, item)
	}
	base.Items = append(fresh, base.Items...)
	data, err := json.Marshal(base)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "news.json")
	if old, _ := os.ReadFile(path); bytes.Equal(old, data) {
		return nil
	}
	return replaceFeedFile(path, data)
}

func replaceFeedFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".feed-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Chmod(f.Name(), 0644); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func archiveArt(ctx context.Context, dir string, a *discordgo.MessageAttachment) string {
	if a == nil || len(a.ID) < 15 || len(a.ID) > 22 || strings.Trim(a.ID, "0123456789") != "" || a.Size <= 0 || a.Size > 4<<20 {
		return ""
	}
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}[a.ContentType]
	u, err := url.Parse(a.URL)
	if ext == "" || err != nil || u.Scheme != "https" || u.Host != "cdn.discordapp.com" || u.User != nil || !strings.HasPrefix(u.Path, "/attachments/") {
		return ""
	}
	name := a.ID + ext
	path := filepath.Join(dir, name)
	if _, err = os.Stat(path); err == nil {
		return name
	}
	req, err := http.NewRequestWithContext(ctx, "GET", a.URL, nil)
	if err != nil {
		return ""
	}
	client := http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(a.Size)+1))
	if err != nil || len(data) != a.Size || http.DetectContentType(data) != a.ContentType || replaceFeedFile(path, data) != nil {
		return ""
	}
	return name
}
