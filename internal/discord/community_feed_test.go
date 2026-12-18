package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/bwmarrin/discordgo"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommunityFeed(t *testing.T) {
	ch := &discordgo.Channel{GuildID: "g", Type: discordgo.ChannelTypeGuildNews}
	roles := []*discordgo.Role{{ID: "g", Permissions: discordgo.PermissionViewChannel}}
	if !publicNews(ch, roles) || publicNews(ch, nil) {
		t.Fatal("public visibility")
	}
	ch.PermissionOverwrites = []*discordgo.PermissionOverwrite{{ID: "g", Deny: discordgo.PermissionViewChannel}}
	if publicNews(ch, roles) {
		t.Fatal("private feed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "baseline.json"), []byte(`{"items":[{"date":"2026-01-01T00:00:00Z","title":"Old"}],"rules":{"body":"Keep"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	post := func(id, channel, author, text string) *discordgo.Message {
		return &discordgo.Message{ID: id, ChannelID: channel, Author: &discordgo.User{ID: author}, Timestamp: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Content: text}
	}
	m := post("1", "news", "bot", "**Hello**\nWorld")
	records := []*discordgo.Message{m, m, post("2", "news", "other", "user"), post("3", "staff", "bot", "staff"), post("4", "news", "bot", "<@1234>")}
	webhook := post("5", "news", "bot", "webhook")
	webhook.WebhookID = "123"
	records = append(records, webhook, nil)
	if items := publicAnnouncements("news", "bot", records); len(items) != 2 || items[0].ID != 1 || items[1].ID != 1 || items[0].Text != m.Content {
		t.Fatal("unexpected Fluxer source")
	}
	for _, title := range []string{"Hello", "Edit"} {
		m.Content = "**" + title + "**\nWorld"
		if err := writeCommunityFeed(context.Background(), dir, "news", "bot", records); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "news.json"))
		var f feed
		if err != nil || json.Unmarshal(raw, &f) != nil || len(f.Items) != 2 || f.Items[0].Title != title || f.Items[0].Body != "World" || f.Items[1].Title != "Old" || len(f.Rules) == 0 {
			t.Fatal(string(raw))
		}
	}
	// Strip leading @everyone / @here tokens, normalize parameterized MIME, and archive multiple attachments.
	var imgBuf bytes.Buffer
	if err := png.Encode(&imgBuf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	origTransport := http.DefaultTransport
	http.DefaultTransport = coverTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(imgBuf.Bytes())), Header: make(http.Header)}, nil
	})
	defer func() { http.DefaultTransport = origTransport }()

	m.Content = "@everyone **Big Update**\nFull body details."
	m.Attachments = []*discordgo.MessageAttachment{
		{ID: "123456789012345601", Size: imgBuf.Len(), ContentType: "image/png; charset=utf-8", URL: "https://cdn.discordapp.com/attachments/1/123456789012345601/one.png"},
		{ID: "123456789012345602", Size: imgBuf.Len(), ContentType: "image/png", URL: "https://cdn.discordapp.com/attachments/1/123456789012345602/two.png"},
	}
	if err := writeCommunityFeed(context.Background(), dir, "news", "bot", records); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "news.json"))
	var multi feed
	if err != nil || json.Unmarshal(raw, &multi) != nil {
		t.Fatal(err, string(raw))
	}
	got := multi.Items[0]
	if got.Title != "Big Update" || got.Body != "Full body details." || got.Image != "123456789012345601.png" || len(got.Images) != 2 || got.Images[1] != "123456789012345602.png" {
		t.Fatalf("unexpected multi-image item: %+v", got)
	}
	if cleaned := cleanFeedTitle("@everyone **Animal Crossing (10/10)** — and **OpenCrossing** is live!"); cleaned != "Animal Crossing (10/10) — and OpenCrossing is live!" {
		t.Fatalf("unexpected cleaned title: %q", cleaned)
	}
}

func TestAnnouncementArt(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
		t.Fatal(err)
	}
	b.WriteString("discard-this")
	a := discordgo.MessageAttachment{ID: "123456789012345678", Filename: "card.png", Size: b.Len(), ContentType: "image/png", URL: "https://cdn.discordapp.com/attachments/42/123456789012345678/card.png?sig=private"}
	for _, change := range []func(*discordgo.MessageAttachment){
		func(x *discordgo.MessageAttachment) { x.Ephemeral = true },
		func(x *discordgo.MessageAttachment) { x.Filename = "SPOILER_card.png" },
		func(x *discordgo.MessageAttachment) { x.URL = strings.Replace(x.URL, "/42/", "/43/", 1) },
		func(x *discordgo.MessageAttachment) {
			x.URL = strings.Replace(x.URL, "cdn.discordapp.com", "example.org", 1)
		},
		func(x *discordgo.MessageAttachment) { x.Size = 4<<20 + 1 },
		func(x *discordgo.MessageAttachment) { x.ID = "123456789012345679" },
	} {
		x := a
		change(&x)
		if announcementArt("42", &x, nil) != nil {
			t.Fatal("accepted invalid source")
		}
	}
	for _, mode := range []string{"ok", "redirect", "truncated", "wrong type"} {
		calls := 0
		art := announcementArt("42", &a, coverTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Header.Get("Authorization") != "" || r.URL.String() != a.URL {
				t.Fatal("unexpected external request")
			}
			res := &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b.Bytes())), Header: make(http.Header)}
			switch mode {
			case "redirect":
				res.StatusCode = 302
				res.Header.Set("Location", "https://example.org")
			case "truncated":
				res.Body = io.NopCloser(bytes.NewReader(b.Bytes()[:10]))
			case "wrong type":
				res.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", a.Size)))
			}
			return res, nil
		}))
		if art == nil || calls != 0 {
			t.Fatal("eager fetch")
		}
		data, kind, err := art.Read(t.Context())
		if (err == nil) != (mode == "ok") || calls != 1 || err == nil && (kind != "png" || bytes.Contains(data, []byte("discard-this"))) {
			t.Fatal(mode)
		}
	}
}
