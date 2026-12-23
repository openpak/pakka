package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestBugForumLifecycle(t *testing.T) {
	var reports int
	staff := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var row map[string]string
		if err := json.NewDecoder(r.Body).Decode(&row); err != nil {
			t.Error(err)
		}
		if r.Method != "POST" || r.URL.Path != "/internal/discord/reports" || r.Header.Get("Authorization") != "Bearer test" || row["reason"] != "Bug · Crash during online play" || row["reporter_id"] != "u1" || row["idempotency_key"] != "bug:200" || row["message_id"] != "200" || row["channel_id"] != "200" || row["guild_id"] != "g1" || len(row) != 6 {
			t.Error("wrong report payload")
		}
		reports++
		w.Write([]byte(`{"id":1}`))
	}))
	defer staff.Close()
	b := testBot()
	b.staffGuild = "g1"
	b.ownID = "999"
	b.publicSupport = true
	b.bugs = &bugForum{guild: "g1", parent: "bugs", root: staff.URL, key: "test"}
	s, _ := discordgo.New("Bot test")
	b.session = s
	forum := &discordgo.Channel{ID: "bugs", GuildID: "g1", Type: discordgo.ChannelTypeGuildForum, AvailableTags: []discordgo.ForumTag{{ID: "n", Name: "New", Moderated: true}, {ID: "f", Name: "Fixed", Moderated: true}}}
	thread := &discordgo.Channel{ID: "200", ParentID: "bugs", GuildID: "g1", OwnerID: "u1", Type: discordgo.ChannelTypeGuildPublicThread, Name: "Crash during online play", AppliedTags: []string{"pc"}}
	other := *thread
	other.ID = "100"
	other.ParentID = "private"
	if err := s.State.GuildAdd(&discordgo.Guild{ID: "g1", Channels: []*discordgo.Channel{forum}, Threads: []*discordgo.Channel{thread, &other}}); err != nil {
		t.Fatal(err)
	}
	var posts, edits int
	s.Client.Transport = coverTransport(func(req *http.Request) (*http.Response, error) {
		data := "{}"
		switch {
		case strings.HasSuffix(req.URL.Path, "/threads/active"):
			data = `{"threads":[{"id":"100","parent_id":"private","guild_id":"g1","type":11,"name":"Crash during online play"},{"id":"150","parent_id":"bugs","guild_id":"g1","type":11,"name":"CRASH during online play!"}]}`
		case strings.HasSuffix(req.URL.Path, "/channels/bugs"):
			raw, _ := json.Marshal(forum)
			data = string(raw)
		case req.Method == "PATCH" && strings.HasSuffix(req.URL.Path, "/channels/200"):
			edits++
			raw, _ := io.ReadAll(req.Body)
			if !strings.Contains(string(raw), `"applied_tags":["pc","n"]`) {
				t.Error("lost tags")
			}
		case strings.HasSuffix(req.URL.Path, "/channels/200/messages"):
			posts++
			var msg discordgo.MessageSend
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
				t.Error(err)
			}
			if posts == 1 && (!strings.Contains(msg.Content, "<#150>") || strings.Contains(msg.Content, "100")) {
				t.Error("duplicate scope")
			}
		default:
			t.Errorf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})
	tm := NewTriageMonitor(TriageOptions{Model: &fakeTriageModel{}, BugChannel: "bugs"})
	b.SetTriage(tm)
	in := incoming("A crash when I join my friend's game.")
	in.ChannelID = "200"
	in.MessageID = "200"
	handle(t, b, in)
	in.MessageID = "201"
	handle(t, b, in)
	in.MessageID = "202"
	in.Content = "<@999> Any updates?"
	in.ReplyToAuthorID = "999"
	handle(t, b, in)
	in.ChannelID = "100"
	handle(t, b, in)
	if len(tm.queue) != 0 || reports != 1 || posts != 1 || edits != 1 {
		t.Fatalf("queue=%d reports=%d posts=%d edits=%d", len(tm.queue), reports, posts, edits)
	}
	fixed := *thread
	fixed.AppliedTags = []string{"pc", "f"}
	if initialTags(forum, &fixed) != nil {
		t.Error("status reset")
	}
}

func TestBugBridgeRejectsRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("followed redirect")
		}
		http.Redirect(w, r, "/redirect", 307)
	}))
	defer server.Close()
	f := bugForum{root: server.URL, key: "test"}
	if f.submit(context.Background(), Incoming{}, "test") == nil {
		t.Fatal("accepted redirect")
	}
}

func TestHelpForumThread(t *testing.T) {
	b := testBot()
	b.staffGuild = "g1"
	b.publicSupport = true
	b.session, _ = discordgo.New("Bot test")
	forum := &discordgo.Channel{ID: "help", GuildID: "g1", Type: discordgo.ChannelTypeGuildForum, AvailableTags: []discordgo.ForumTag{{ID: "es", Name: "Español"}}}
	thread := &discordgo.Channel{ID: "200", ParentID: "help", GuildID: "g1", Type: discordgo.ChannelTypeGuildPublicThread, Name: "Error 2123-0011", AppliedTags: []string{"es"}}
	private := *thread
	private.ID = "201"
	private.Type = discordgo.ChannelTypeGuildPrivateThread
	if err := b.session.State.GuildAdd(&discordgo.Guild{ID: "g1", Channels: []*discordgo.Channel{forum}, Threads: []*discordgo.Channel{thread, &private}}); err != nil {
		t.Fatal(err)
	}
	tm := NewTriageMonitor(TriageOptions{Model: &fakeTriageModel{}, HelpChannel: "help"})
	b.SetTriage(tm)
	in := incoming("Necesito ayuda")
	in.ChannelID = "200"
	in.MessageID = "200"
	handle(t, b, in)
	if len(tm.queue) != 1 {
		t.Fatal("missing help request")
	}
	got := <-tm.queue
	if got.ChannelID != "200" || got.scopeID() != "help" || !strings.Contains(got.Content, thread.Name) || tm.replyLanguage(got) != "Spanish" || strings.Contains(got.Content, "Bug:") {
		t.Fatal("wrong help routing")
	}
	b.ownID = "999"
	in.MessageID = "301"
	in.Content = "Try checking your firmware and error code."
	handle(t, b, in)
	if len(tm.queue) != 0 {
		t.Fatal("ordinary Help comment triggered triage")
	}
	in.MessageID = "302"
	in.Content = "<@999> can you check my error code?"
	handle(t, b, in)
	if len(tm.queue) != 1 || !(<-tm.queue).DirectMention {
		t.Fatal("explicit Help mention was lost")
	}
	in.MessageID = "303"
	in.Content = "Here are the requested details"
	in.ReplyToMessageID = "250"
	in.ReplyToAuthorID = "999"
	handle(t, b, in)
	if len(tm.queue) != 1 || !(<-tm.queue).ReplyToBot {
		t.Fatal("direct reply to Pakka was lost")
	}
	in.ChannelID = "201"
	handle(t, b, in)
	if len(tm.queue) != 0 {
		t.Fatal("private support thread entered public triage")
	}
}
