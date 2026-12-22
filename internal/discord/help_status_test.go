package discord

import (
	"context"
	"encoding/json"
	"fmt"
	d "github.com/bwmarrin/discordgo"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOwnerSignal(t *testing.T) {
	for _, s := range []string{"That worked, thanks!", "¡Ya funciona!", "Funcionou, obrigado!", "Gelöst", "Ça marche", "Risolto", "解決しました！", "해결됐어요", "Działa", "Opgelost", "Решено"} {
		if ownerSignal(s) != helpSolved {
			t.Errorf("missed %s", s)
		}
	}
	for _, s := range []string{"thanks", "not fixed", "worked?", "solved?", "that worked but it broke again", "> solved", "no funcionó", "não funcionou", "still not working"} {
		if ownerSignal(s) == helpSolved {
			t.Errorf("false confirmation %s", s)
		}
	}
}
func TestHelpLifecycle(t *testing.T) {
	for _, row := range [][3]string{{"", "start", helpOpen}, {helpOpen, "valid_help", helpWaiting}, {helpWaiting, "valid_bug", helpStaff}, {helpWaiting, "needs_staff", helpStaff}, {helpWaiting, "still", helpWaiting}, {helpWaiting, ownerSignal("didn't work"), helpStaff}, {helpStaff, helpSolved, helpSolved}, {helpSolved, "valid_help", helpSolved}, {helpSolved, ownerSignal("reopen"), helpOpen}, {helpInactive, "activity", helpOpen}, {helpSolved, helpInactive, helpSolved}, {helpStaff, helpInactive, helpStaff}, {helpWaiting, helpInactive, helpInactive}} {
		if got := nextHelp(row[0], row[1]); got != row[2] {
			t.Errorf("%v got %s", row, got)
		}
	}
}
func TestHelpStatusOwnerOnly(t *testing.T) {
	b := testBot()
	b.staffGuild = "g1"
	b.publicSupport = true
	b.session, _ = d.New("Bot test")
	f := &d.Channel{ID: "help", GuildID: "g1", Type: d.ChannelTypeGuildForum, AvailableTags: []d.ForumTag{{ID: "open", Name: helpOpen, Moderated: true}, {ID: "solved", Name: helpSolved, Moderated: true}, {ID: "inactive", Name: helpInactive, Moderated: true}}}
	c := &d.Channel{ID: "200", GuildID: "g1", ParentID: "help", Type: d.ChannelTypeGuildPublicThread, OwnerID: "owner", ThreadMetadata: &d.ThreadMetadata{}, AppliedTags: []string{"es", "switch", "open"}}
	if err := b.session.State.GuildAdd(&d.Guild{ID: "g1", Channels: []*d.Channel{f}, Threads: []*d.Channel{c}}); err != nil {
		t.Fatal(err)
	}
	var changes int
	b.session.Client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		var response any = c
		if r.Method == "PATCH" {
			var patch d.ChannelEdit
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Fatal(err)
			}
			if patch.AppliedTags == nil || !slices.Equal(*patch.AppliedTags, []string{"es", "switch", "solved"}) {
				t.Fatal("wrong tags")
			}
			changes++
		} else if strings.HasSuffix(r.URL.Path, "/help") {
			response = f
		}
		data, _ := json.Marshal(response)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data))), Header: make(http.Header)}, nil
	})
	b.SetTriage(NewTriageMonitor(TriageOptions{Model: &fakeTriageModel{}, HelpChannel: "help"}))
	in := incoming("solved")
	in.ChannelID = "200"
	in.MessageID = "201"
	handle(t, b, in)
	if changes != 0 {
		t.Fatal("peer solved")
	}
	in.AuthorID = "owner"
	handle(t, b, in)
	if changes != 1 {
		t.Fatal("owner could not solve")
	}
	c.ThreadMetadata.Locked = true
	if err := b.statuses.update(context.Background(), "help", "200", helpOpen, time.Now()); err != nil || changes != 1 {
		t.Fatal("locked post changed")
	}
	c.AppliedTags = []string{"1", "2", "3", "4", "5"}
	if replaceStatus(f, c, helpOpen) != nil {
		t.Fatal("discarded user tags")
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, age := range []time.Duration{7*24*time.Hour - time.Millisecond, 7 * 24 * time.Hour} {
		c.LastMessageID = fmt.Sprint((now.Add(-age).UnixMilli() - 1420070400000) << 22)
		if quietWeek(c, now) != (age >= 7*24*time.Hour) {
			t.Fatal(age)
		}
	}
}
