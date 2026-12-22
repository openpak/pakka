package discord

import (
	"github.com/bwmarrin/discordgo"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSuggestionScopeAndVotes(t *testing.T) {
	f := bugForum{guild: "g1", parent: "ideas"}
	c := &discordgo.Channel{ID: "200", Type: discordgo.ChannelTypeGuildPublicThread, GuildID: "g1", ParentID: "ideas", Name: "Add local multiplayer game filters"}
	other := *c
	other.ID = "100"
	other.Name = "Multiplayer game filters"
	if f.similarIdea(c, []*discordgo.Channel{&other}) != "100" {
		t.Fatal("no duplicate hint")
	}
	other.ParentID = "private"
	if f.similarIdea(c, []*discordgo.Channel{&other}) != "" {
		t.Fatal("private match")
	}
	if votes(&discordgo.Message{Reactions: []*discordgo.MessageReactions{{Count: 7, Me: true, Emoji: &discordgo.Emoji{Name: "👍"}}}}) != 6 {
		t.Fatal("bot vote counted")
	}
	forum := &discordgo.Channel{AvailableTags: []discordgo.ForumTag{{ID: "n", Name: "New", Moderated: true}, {ID: "p", Name: "Planned", Moderated: true}}}
	c.AppliedTags = []string{"feature", "n"}
	if strings.Join(statusTags(forum, c, "Planned"), ",") != "feature,p" {
		t.Fatal("tag replacement")
	}
	c.AppliedTags = []string{"1", "2", "3", "4", "5"}
	if statusTags(forum, c, "Planned") != nil {
		t.Fatal("lost tags")
	}
}
func TestSuggestionReplies(t *testing.T) {
	b := testBot()
	b.ownID = "999"
	b.ideas = &bugForum{guild: "g1", parent: "ideas"}
	s, _ := discordgo.New("Bot test")
	b.session = s
	thread := &discordgo.Channel{ID: "200", Type: discordgo.ChannelTypeGuildPublicThread, GuildID: "g1", ParentID: "ideas", Name: "Custom friends lists"}
	if err := s.State.GuildAdd(&discordgo.Guild{ID: "g1", Threads: []*discordgo.Channel{thread}}); err != nil {
		t.Fatal(err)
	}
	var posts, reactions int
	s.Client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		data := "{}"
		switch {
		case strings.HasSuffix(r.URL.Path, "/200/messages"):
			posts++
		case strings.Contains(r.URL.Path, "/reactions/"):
			reactions++
		case strings.HasSuffix(r.URL.Path, "/threads/active"), strings.HasSuffix(r.URL.Path, "/channels/ideas"):
		default:
			t.Error(r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})
	in := incoming("A great idea")
	in.ChannelID = "200"
	in.MessageID = "200"
	handle(t, b, in)
	in.MessageID = "201"
	handle(t, b, in)
	if posts != 1 || reactions != 1 {
		t.Fatal(posts, reactions)
	}
	in.Content = "<@999> status?"
	handle(t, b, in)
	in.MessageID = "202"
	in.Content = "What about this?"
	in.ReplyToAuthorID = "999"
	handle(t, b, in)
	if posts != 1 || reactions != 1 {
		t.Fatal("unexpected follow-up", posts, reactions)
	}
}
