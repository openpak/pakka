package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"pakka/internal/publisher"

	"github.com/bwmarrin/discordgo"
)

// Only the bot's own already-public announcements are eligible for the archive.
// No model, command, user identity or staff-channel fallback participates.
func (b *Bot) RunCommunityFeed(ctx context.Context, dir, channel string, fluxer *publisher.Fluxer, log *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		check, cancel := context.WithTimeout(ctx, 35*time.Second)
		err := b.syncCommunityFeed(check, dir, channel, fluxer)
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

func (b *Bot) syncCommunityFeed(ctx context.Context, dir, channel string, fluxer *publisher.Fluxer) error {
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
	var fluxErr error
	if fluxer != nil {
		fluxErr = fluxer.Sync(ctx, publicAnnouncements(channel, me.ID, messages))
	}
	if dir != "" {
		return errors.Join(fluxErr, writeCommunityFeed(ctx, dir, channel, me.ID, messages))
	}
	return fluxErr
}

func publicAnnouncementText(channel, self string, m *discordgo.Message) string {
	if m == nil || m.ID == "" || m.ChannelID != channel || m.Author == nil || self == "" || m.Author.ID != self || m.WebhookID != "" || m.Type != discordgo.MessageTypeDefault {
		return ""
	}
	text := strings.TrimSpace(m.Content)
	if strings.Contains(text, "<@") || strings.Contains(text, "<#") {
		return ""
	}
	return text
}

func publicAnnouncements(channel, self string, messages []*discordgo.Message) []publisher.PublicAnnouncement {
	var out []publisher.PublicAnnouncement
	for _, m := range messages {
		text := publicAnnouncementText(channel, self, m)
		if text == "" {
			continue
		}
		if id, err := strconv.ParseUint(m.ID, 10, 64); err == nil && id > 0 {
			item := publisher.PublicAnnouncement{ID: id, Text: text, Edited: m.EditedTimestamp != nil}
			for _, a := range m.Attachments {
				if art := announcementArt(channel, a, nil); art != nil {
					item.Art = art
					break
				}
			}
			out = append(out, item)
		}
	}
	return out
}

type feedItem struct {
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	Date   time.Time `json:"date"`
	Image  string    `json:"image,omitempty"`
	Images []string  `json:"images,omitempty"`
}
type feed struct {
	Items []feedItem      `json:"items"`
	Rules json.RawMessage `json:"rules,omitempty"`
}

func cleanFeedTitle(raw string) string {
	t := strings.TrimSpace(raw)
	for {
		lower := strings.ToLower(t)
		switch {
		case strings.HasPrefix(lower, "@everyone"):
			t = strings.TrimLeft(t[len("@everyone"):], " \t:-–—·")
		case strings.HasPrefix(lower, "@here"):
			t = strings.TrimLeft(t[len("@here"):], " \t:-–—·")
		default:
			t = strings.TrimLeft(t, "# \t")
			t = strings.ReplaceAll(t, "**", "")
			return strings.Trim(t, " *#\r\t")
		}
	}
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
		text := publicAnnouncementText(channel, self, m)
		if text == "" || seen[m.ID] || !m.Timestamp.After(cutoff) {
			continue
		}
		seen[m.ID] = true
		title, body, _ := strings.Cut(text, "\n")
		item := feedItem{Title: cleanFeedTitle(title), Body: strings.TrimSpace(body), Date: m.Timestamp.UTC()}
		for _, a := range m.Attachments {
			if len(item.Images) >= 8 {
				break
			}
			if image := archiveArt(ctx, dir, a); image != "" {
				item.Images = append(item.Images, image)
			}
		}
		if len(item.Images) > 0 {
			item.Image = item.Images[0]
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

func normalizeArchiveMIME(raw string) string {
	mime, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), ";")
	mime = strings.TrimSpace(mime)
	if mime == "image/jpg" {
		return "image/jpeg"
	}
	return mime
}

func archiveArt(ctx context.Context, dir string, a *discordgo.MessageAttachment) string {
	if a == nil || len(a.ID) < 15 || len(a.ID) > 22 || strings.Trim(a.ID, "0123456789") != "" || a.Size <= 0 || a.Size > 4<<20 {
		return ""
	}
	mime := normalizeArchiveMIME(a.ContentType)
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}[mime]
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
	if err != nil || len(data) != a.Size || normalizeArchiveMIME(http.DetectContentType(data)) != mime || replaceFeedFile(path, data) != nil {
		return ""
	}
	return name
}

// Only fetch the selected attachment from the original public channel.
// Signed CDN URLs never enter the Fluxer request, receipts or audit.
func announcementArt(channel string, a *discordgo.MessageAttachment, transport http.RoundTripper) *publisher.AnnouncementArt {
	if a == nil || a.Ephemeral || strings.HasPrefix(a.Filename, "SPOILER_") || len(a.ID) < 15 || len(a.ID) > 20 || a.Size <= 0 || a.Size > 4<<20 || (a.ContentType != "image/jpeg" && a.ContentType != "image/png") {
		return nil
	}
	id, err := strconv.ParseUint(a.ID, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != a.ID {
		return nil
	}
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host != "cdn.discordapp.com" || u.User != nil || u.Fragment != "" {
		return nil
	}
	prefix := "/attachments/" + channel + "/" + a.ID + "/"
	name, ok := strings.CutPrefix(u.Path, prefix)
	if !ok || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, "SPOILER_") {
		return nil
	}
	address, size, mime := a.URL, a.Size, a.ContentType
	return &publisher.AnnouncementArt{ID: a.ID, Read: func(ctx context.Context) ([]byte, string, error) {
		unavailable := errors.New("announcement art unavailable")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, "", unavailable
		}
		client := http.Client{Timeout: 6 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Do(req)
		if err != nil {
			return nil, "", unavailable
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, "", unavailable
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, int64(size)+1))
		if err != nil || len(data) != size {
			return nil, "", unavailable
		}
		config, kind, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || "image/"+kind != mime || config.Width < 1 || config.Height < 1 || config.Width > 4096 || config.Height > 4096 || config.Width*config.Height > 8_000_000 {
			return nil, "", unavailable
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, "", unavailable
		}
		// Re-encode to strip source metadata and any trailing data.
		var clean bytes.Buffer
		if kind == "jpeg" {
			err = jpeg.Encode(&clean, img, &jpeg.Options{Quality: 92})
		} else {
			err = png.Encode(&clean, img)
		}
		if err != nil || clean.Len() > 4<<20 {
			return nil, "", unavailable
		}
		return clean.Bytes(), kind, nil
	}}
}
