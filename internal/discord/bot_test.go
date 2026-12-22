package discord

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/config"
	"pakka/internal/diagnostics"
	"pakka/internal/eshop"
	"pakka/internal/investigate"
)

type fakeSender struct {
	posts []string
}

func (f *fakeSender) ChannelMessageSend(channelID, content string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.posts = append(f.posts, content)
	return &discordgo.Message{ChannelID: channelID, Content: content}, nil
}

func testBot() *Bot {
	cfg := config.Config{CheckTimeout: 5 * time.Second, InvestigateSteps: 5, DiscordPrefix: "!pakka"}
	return &Bot{
		runner:       diagnostics.NewRunner(cfg),
		investigator: investigate.NewInvestigator(cfg),
		model:        nil,
		prefix:       "!pakka",
		guilds:       map[string]bool{},
		channels:     map[string]bool{},
		ops:          map[string]bool{},
		modRoles:     map[string]bool{},
		log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func handle(t *testing.T, b *Bot, in Incoming) []string {
	t.Helper()
	sender := &fakeSender{}
	b.Handle(context.Background(), sender, in)
	return sender.posts
}

func incoming(content string) Incoming {
	return Incoming{AuthorID: "u1", GuildID: "g1", ChannelID: "c1", Content: content}
}

func TestIgnoresNonCommands(t *testing.T) {
	b := testBot()
	if posts := handle(t, b, incoming("hello")); len(posts) != 0 {
		t.Errorf("plain chat got %d replies", len(posts))
	}
	botMsg := incoming("!pakka help")
	botMsg.AuthorBot = true
	if posts := handle(t, b, botMsg); len(posts) != 0 {
		t.Errorf("bot message got %d replies", len(posts))
	}
}

func staffBot() *Bot {
	b := testBot()
	b.ownerLookup = func(string) (string, error) { return "u1", nil }
	return b
}

func TestRedirectAndCooldown(t *testing.T) {
	b := testBot()
	b.redirectChannel = "c1"
	b.ownID = "999"
	for _, text := range []string{"hi", "please help", "!pakka", "!pakkahelp", "!pakka network", "<@999>", "hello <@999>", "<@999> help me", communityHelp} {
		if got := handle(t, b, incoming(text)); len(got) != 0 {
			t.Fatalf("unexpected redirect for %q: %v", text, got)
		}
	}
	reply := incoming("thanks")
	reply.ReplyToAuthorID = "999"
	if got := handle(t, b, reply); len(got) != 0 {
		t.Fatal(got)
	}
	for _, text := range []string{"!pakka help", "<@999> Help"} {
		b := testBot()
		b.redirectChannel = "c1"
		b.ownID = "999"
		in := incoming(text)
		if got := handle(t, b, in); len(got) != 1 || got[0] != communityHelp {
			t.Fatalf("%s: %v", text, got)
		}
		if len(handle(t, b, in)) != 0 {
			t.Fatal("repeat redirect")
		}
		in.AuthorID = "other"
		if len(handle(t, b, in)) != 0 {
			t.Fatal("repeat public redirect from another user")
		}
	}
}

func TestAckCommands(t *testing.T) {
	newAcked := func() *Bot {
		b := testBot()
		b.ownerLookup = func(string) (string, error) { return "u1", nil }
		targets := ParseTargets("Core/accounts=https://x.invalid/")
		prober := funcProber(func(_ context.Context, _ Target) (bool, string) { return true, "ok" })
		b.agentMonitor = NewMonitor(targets, time.Minute, prober, &fakeAnnouncer{}, "status1", b.log)
		return b
	}
	posts := handle(t, newAcked(), incoming("!pakka ack"))
	if len(posts) != 1 || !strings.Contains(posts[0], "nothing acked") {
		t.Errorf("bare ack = %v", posts)
	}
	b := newAcked()
	posts = handle(t, b, incoming("!pakka ack accounts 30m"))
	if len(posts) != 1 || !strings.Contains(posts[0], "acked **Core/accounts** for 30m") {
		t.Errorf("ack = %v", posts)
	}
	posts = handle(t, b, incoming("!pakka ack"))
	if len(posts) != 1 || !strings.Contains(posts[0], "Core/accounts") {
		t.Errorf("ack list = %v", posts)
	}
	posts = handle(t, b, incoming("!pakka ack nope"))
	if len(posts) != 1 || !strings.Contains(posts[0], "unknown target") {
		t.Errorf("bad ack = %v", posts)
	}
	posts = handle(t, b, incoming("!pakka unack accounts"))
	if len(posts) != 1 || !strings.Contains(posts[0], "unacked") {
		t.Errorf("unack = %v", posts)
	}
	for _, cmd := range []string{"ack accounts", "unack accounts"} {
		in := incoming("!pakka " + cmd)
		in.AuthorID = "player" + cmd
		denied := handle(t, b, in)
		if len(denied) != 0 {
			t.Fatalf("unprivileged alert command: %v", denied)
		}
	}
	b.agentMonitor = nil
	posts = handle(t, b, incoming("!pakka ack a"))
	if len(posts) != 1 || !strings.Contains(posts[0], "not configured") {
		t.Errorf("ack without monitor = %v", posts)
	}
}

func TestGuildAllowlist(t *testing.T) {
	b := testBot()
	b.guilds["g1"] = true
	b.redirectChannel = "c1"
	if posts := handle(t, b, incoming("!pakka help")); len(posts) != 1 {
		t.Errorf("allowed guild got %d replies", len(posts))
	}
	other := incoming("!pakka help")
	other.GuildID = "g2"
	if posts := handle(t, b, other); len(posts) != 0 {
		t.Errorf("blocked guild got %d replies", len(posts))
	}
}

func TestRunFixture(t *testing.T) {
	posts := handle(t, staffBot(), incoming("!pakka run local-misconfig"))
	if len(posts) != 1 {
		t.Fatalf("posts = %v", posts)
	}
	if !strings.Contains(posts[0], "local-misconfig") || !strings.Contains(posts[0], "dns.resolve") {
		t.Errorf("posts = %v", posts)
	}
}

func TestRunUnknownScenario(t *testing.T) {
	posts := handle(t, staffBot(), incoming("!pakka run nope"))
	if len(posts) != 1 || !strings.Contains(posts[0], "run failed") {
		t.Errorf("posts = %v", posts)
	}
}

func TestInvestigateFixture(t *testing.T) {
	posts := handle(t, staffBot(), incoming("!pakka investigate fixture service-outage cannot connect"))
	if len(posts) != 1 {
		t.Fatalf("posts = %v", posts)
	}
	if !strings.Contains(posts[0], "service-outage") {
		t.Errorf("posts = %v", posts)
	}
}

func TestInvestigateLiveWithoutModel(t *testing.T) {
	posts := handle(t, staffBot(), incoming("!pakka investigate live cannot connect"))
	if len(posts) != 1 || !strings.Contains(posts[0], "AI assistant is not enabled") || strings.Contains(strings.ToLower(posts[0]), "agy") {
		t.Errorf("posts = %v", posts)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("short"); got != "short" {
		t.Errorf("short changed: %q", got)
	}
	long := truncate(strings.Repeat("x", 3000))
	if n := len([]rune(long)); n > 2000 {
		t.Errorf("truncated to %d runes", n)
	}
	if !strings.Contains(long, "truncated") {
		t.Errorf("missing marker: %q", long[len(long)-20:])
	}
}

func TestListenChannels(t *testing.T) {
	b := staffBot()
	b.channels["c1"] = true
	if posts := handle(t, b, incoming("!pakka help")); len(posts) != 1 {
		t.Errorf("listed channel got %d replies", len(posts))
	}
	other := incoming("!pakka help")
	other.ChannelID = "c2"
	if posts := handle(t, b, other); len(posts) != 0 {
		t.Errorf("unlisted channel got %d replies", len(posts))
	}
}

func TestOpsRestriction(t *testing.T) {
	b := staffBot()
	b.ops["ops1"] = true
	if posts := handle(t, b, incoming("!pakka investigate live x")); len(posts) != 1 || !strings.Contains(posts[0], "ops channels") {
		t.Errorf("non-ops investigate: %v", posts)
	}
	ops := incoming("!pakka investigate fixture all-pass x")
	ops.ChannelID = "ops1"
	if posts := handle(t, b, ops); len(posts) != 1 || !strings.Contains(posts[0], "healthy") {
		t.Errorf("ops investigate: %v", posts)
	}
	if posts := handle(t, b, incoming("!pakka run all-pass")); len(posts) != 1 || !strings.Contains(posts[0], "**run**") {
		t.Errorf("staff run failed: %v", posts)
	}
}

func TestNewSurfacesGatewayWarnings(t *testing.T) {
	cfg := config.Config{DiscordPrefix: "!pakka", DiscordToken: "test-token"}
	b, err := New(cfg, diagnostics.NewRunner(cfg), investigate.NewInvestigator(cfg), nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if b.session.LogLevel != discordgo.LogWarning {
		t.Errorf("LogLevel = %d, want LogWarning", b.session.LogLevel)
	}
}

func TestMentionOwnRole(t *testing.T) {
	b := testBot()
	b.ownerLookup = func(string) (string, error) { return "u1", nil }
	b.ownID = "999"
	b.roleLookup = func(guildID string) ([]string, error) { return []string{"pakkarole"}, nil }
	if posts := handle(t, b, incoming("<@&pakkarole> help")); len(posts) != 1 {
		t.Errorf("own-role mention got %d replies", len(posts))
	}
	if posts := handle(t, b, incoming("<@&otherrole> help")); len(posts) != 0 {
		t.Errorf("foreign-role mention got %d replies", len(posts))
	}
	// Without a lookup, role mentions never match.
	b2 := testBot()
	b2.ownID = "999"
	if posts := handle(t, b2, incoming("<@&pakkarole> help")); len(posts) != 0 {
		t.Errorf("unverifiable role mention got %d replies", len(posts))
	}
}

func TestEshopCommand(t *testing.T) {
	b := staffBot()
	if posts := handle(t, b, incoming("!pakka eshop")); len(posts) != 1 || !strings.Contains(posts[0], "not configured") {
		t.Fatalf("unconfigured eshop -> %v", posts)
	}
	var cat eshop.Catalog
	var rel eshop.Releases
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	b.SetEshopWatcher(eshop.New(cat, rel, nil, nil, nil, "", "", nil, log))
	posts := handle(t, b, incoming("!pakka eshop"))
	if len(posts) != 1 || !strings.Contains(posts[0], "eShop watch") || !strings.Contains(posts[0], "sync: not configured") {
		t.Fatalf("eshop status -> %v", posts)
	}
}

func TestMentionOwnerBypass(t *testing.T) {
	b := testBot()
	b.ownID = "999"
	b.modRoles["mod1"] = true
	b.ownerLookup = func(guildID string) (string, error) { return "owner1", nil }
	owner := incoming("<@999> help")
	owner.AuthorID = "owner1"
	if posts := handle(t, b, owner); len(posts) != 1 {
		t.Errorf("owner mention got %d replies", len(posts))
	}
	pleb := incoming("<@999> help")
	pleb.AuthorID = "u9"
	if posts := handle(t, b, pleb); len(posts) != 0 {
		t.Errorf("non-owner mention got %d replies", len(posts))
	}
}

type fakeCrossposter struct {
	sent       []string
	crossposts []string
}

func (f *fakeCrossposter) ChannelMessageSend(channelID, content string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.sent = append(f.sent, channelID+":"+content)
	return &discordgo.Message{ID: "msg-1", ChannelID: channelID, Content: content}, nil
}

func (f *fakeCrossposter) ChannelMessageCrosspost(channelID, messageID string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	f.crossposts = append(f.crossposts, channelID+"/"+messageID)
	return &discordgo.Message{ID: messageID, ChannelID: channelID}, nil
}

func TestAutoCrosspost(t *testing.T) {
	fc := &fakeCrossposter{}
	s := AutoCrosspost(fc, fc, "news-ch", nil)
	if _, err := s.ChannelMessageSend("news-ch", "## Headline"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChannelMessageSend("other-ch", "plain"); err != nil {
		t.Fatal(err)
	}
	if len(fc.crossposts) != 1 || fc.crossposts[0] != "news-ch/msg-1" {
		t.Fatalf("crossposts = %v, want [news-ch/msg-1]", fc.crossposts)
	}
}

func TestPrivilegedAccessRequiresCurrentStaff(t *testing.T) {
	b := testBot()
	b.ownID = "999"
	in := incoming("<@999> help")
	if posts := handle(t, b, in); len(posts) != 0 {
		t.Fatal("empty role configuration opened privileged mentions")
	}
	owner := "u1"
	b.ownerLookup = func(string) (string, error) { return owner, nil }
	if !b.isStaff(in) {
		t.Fatal("current owner refused")
	}
	owner = "new"
	if b.isStaff(in) {
		t.Fatal("previous owner retained access")
	}
	b.modRoles["mod"] = true
	in.Roles = []string{"mod"}
	b.staffGuild = "g1"
	if !b.isStaff(in) {
		t.Fatal("configured moderator refused")
	}
	for _, guild := range []string{"", "other"} {
		if b.isMod(guild, "new", in.Roles) {
			t.Fatalf("privileged access outside staff guild %q", guild)
		}
	}
	b.guilds["different"] = true
	if b.isStaff(in) {
		t.Fatal("guild allowlist ignored")
	}
}

// Exercise command-specific authorization independently of gateway redirects.
func dispatchCommand(t *testing.T, b *Bot, in Incoming) []string {
	t.Helper()
	s := &fakeSender{}
	b.runCommand(context.Background(), s, in, strings.Fields(strings.TrimPrefix(in.Content, b.prefix)))
	return s.posts
}
