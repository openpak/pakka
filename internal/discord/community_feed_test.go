package discord

import (
	"context"
	"encoding/json"
	"github.com/bwmarrin/discordgo"
	"os"
	"path/filepath"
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
}
