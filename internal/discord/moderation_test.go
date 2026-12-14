package discord

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/moderation"
)

type fakeModExec struct {
	timeouts []string
	kicks    []string
	bans     []string
	posted   []string
	updated  []string
}

func (f *fakeModExec) Timeout(guildID, userID string, _ time.Time) error {
	f.timeouts = append(f.timeouts, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) Kick(guildID, userID, _ string) error {
	f.kicks = append(f.kicks, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) Ban(guildID, userID, _ string) error {
	f.bans = append(f.bans, guildID+"/"+userID)
	return nil
}
func (f *fakeModExec) PostReview(_ string, content string, _ []discordgo.MessageComponent) (string, error) {
	f.posted = append(f.posted, content)
	return "rev-msg-1", nil
}
func (f *fakeModExec) UpdateReview(_, _, content string, _ []discordgo.MessageComponent) error {
	f.updated = append(f.updated, content)
	return nil
}

type staticScreener struct {
	verdict moderation.Assessment
}

func (s staticScreener) ModelName() string { return "fast" }
func (s staticScreener) Screen(_ context.Context, _ moderation.Message, _ []moderation.Message) (moderation.Assessment, error) {
	return s.verdict, nil
}

func TestModerationReviewButtonsAndCommands(t *testing.T) {
	b := testBot()
	b.modRoles["modrole"] = true
	exec := &fakeModExec{}
	b.modExec = exec
	svc := moderation.New(moderation.Options{
		Screener: staticScreener{verdict: moderation.Assessment{
			Flag: true, Severity: moderation.SeverityHigh, Category: "harassment",
			Reason: "Direct abuse.", SuggestedAction: moderation.SuggestSilence,
		}},
		Log: b.log,
	})
	b.SetModeration(svc, "modrev", nil)

	c := svc.Process(context.Background(), moderation.Message{
		Source: "discord", GuildID: "g1", RoomID: "c1", MessageID: "m99", AuthorID: "baduser", Content: "abusive message",
	})
	if c == nil || len(exec.posted) != 1 {
		t.Fatalf("expected review post, c=%+v posted=%d", c, len(exec.posted))
	}

	// Non-mod button click is rejected.
	if got := b.HandleModButton("g1", "pleb", nil, "pakka:mod:silence1h:"+c.ID); !strings.Contains(got, "Only moderators") {
		t.Fatalf("non-mod got %q", got)
	}
	if len(exec.timeouts) != 0 {
		t.Fatal("non-mod triggered timeout")
	}

	// Moderator clicks Silence 1h.
	if got := b.HandleModButton("g1", "mod1", []string{"modrole"}, "pakka:mod:silence1h:"+c.ID); !strings.Contains(got, "silenced") {
		t.Fatalf("mod silence got %q", got)
	}
	if len(exec.timeouts) != 1 || exec.timeouts[0] != "g1/baduser" {
		t.Fatalf("timeouts = %v", exec.timeouts)
	}
	if len(exec.updated) != 1 || !strings.Contains(exec.updated[0], "Resolved:") {
		t.Fatalf("expected updated review message, got %v", exec.updated)
	}

	// Second click cannot double-act.
	if got := b.HandleModButton("g1", "mod1", []string{"modrole"}, "pakka:mod:ban:"+c.ID); !strings.Contains(got, "already") {
		t.Fatalf("double action got %q", got)
	}
	if len(exec.bans) != 0 {
		t.Fatal("resolved case should not ban")
	}

	// Command path: ban another user via !pakka mod ban.
	c2 := svc.Process(context.Background(), moderation.Message{
		Source: "discord", GuildID: "g1", RoomID: "c1", AuthorID: "baduser2", Content: "scam link",
	})
	if c2 == nil {
		t.Fatal("expected second case")
	}
	in := incoming("!pakka mod ban " + c2.ID + " phishing")
	in.Roles = []string{"modrole"}
	posts := handle(t, b, in)
	if len(posts) != 1 || !strings.Contains(posts[0], "second moderator") || len(exec.bans) != 0 {
		t.Fatalf("first vote %v", posts)
	}
	handle(t, b, in)
	if len(exec.bans) != 0 {
		t.Fatal("one moderator approved twice")
	}
	in.AuthorID = "mod2"
	posts = handle(t, b, in)
	if len(posts) != 1 || !strings.Contains(posts[0], "banned") {
		t.Fatalf("mod ban command = %v", posts)
	}
	if len(exec.bans) != 1 || exec.bans[0] != "g1/baduser2" {
		t.Fatalf("bans = %v", exec.bans)
	}
}

func TestShouldMonitorExcludesStaffChannels(t *testing.T) {
	b := testBot()
	b.staff = map[string]string{"modlog": "mod1", "alerts": "al1"}
	svc := moderation.New(moderation.Options{Screener: staticScreener{}, Log: b.log})
	b.SetModeration(svc, "rev1", nil)
	if b.shouldMonitorChannel("rev1") || b.shouldMonitorChannel("mod1") || b.shouldMonitorChannel("al1") {
		t.Fatal("staff/review channel should never be monitored")
	}
	if !b.shouldMonitorChannel("general") {
		t.Fatal("general channel should be monitored")
	}
}

func TestWarningTranslations(t *testing.T) {
	c := moderation.Case{ID: "mod-1234", Category: "spam", Reason: "unsafe @everyone", Excerpt: "unsafe"}
	for _, lang := range []string{"en", "es", "pt", "fr", "de", "it"} {
		for _, n := range []moderation.Notice{{Count: 2, Expires: time.Now()}, {Count: 3, Next: 24 * time.Hour, Review: true}, {Reversed: true}} {
			text := warningText(lang, c, n)
			if strings.Contains(text, "unsafe") || strings.Contains(text, "%!") || !strings.Contains(text, c.ID) || !strings.Contains(text, "openpak.org/help") || !strings.Contains(text, translations[lang].appeal) {
				t.Fatal(lang, text)
			}
		}
	}
}

func TestStaffCaseListIsGuildScoped(t *testing.T) {
	b := testBot()
	b.modRoles["staff"] = true
	svc := moderation.New(moderation.Options{Screener: staticScreener{verdict: moderation.Assessment{Flag: true, Severity: moderation.SeverityHigh, Category: "harassment", Reason: "review"}}, Log: b.log})
	b.mod = svc
	for _, g := range []string{"local", "other"} {
		if svc.Process(context.Background(), moderation.Message{Source: "discord", GuildID: g, RoomID: g, AuthorID: g + "-user", Content: "synthetic moderation input"}) == nil {
			t.Fatal("case missing")
		}
	}
	got := b.cmdMod(Incoming{GuildID: "local", AuthorID: "mod", Roles: []string{"staff"}}, []string{"list"})
	if strings.Contains(got, "other-user") || !strings.Contains(got, "local-user") {
		t.Fatalf("unexpected case list %q", got)
	}
}
