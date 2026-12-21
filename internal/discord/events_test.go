package discord

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"io"
	"log/slog"
	"pakka/internal/liveevents"
	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

func eventsBot(t *testing.T) (*Bot, *int, *string) {
	t.Helper()
	published := 0
	cancelled := ""

	mk8d := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tournaments":
			_, _ = w.Write([]byte(`{"items":[{"id":9001,"name":"Weekend Cup","community_code":"1111-2222-3333","participants":5,"season":1}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/tournaments/validate":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/tournaments":
			published++
			_, _ = w.Write([]byte(`{"ok":true,"tournament":{"id":9002,"name":"Night Cup"}}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/tournaments/"):
			cancelled = strings.TrimPrefix(r.URL.Path, "/internal/v1/tournaments/")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
			_, _ = w.Write([]byte(`{"game":"mk8d","namespace":"switch","event_id":9001,"participants":[{"subject":"001122","score":120,"team":0}]}`))
		}
	}))
	t.Cleanup(mk8d.Close)

	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"status":"granted"}],"unknown":[]}`))
	}))
	t.Cleanup(rw.Close)

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ov := &discordOV{}
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatTournament: true, publisher.CatLiveEvent: true},
		OpenVerseURL: "x", OpenVerseKey: "k", Store: st,
	}, ov, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	le, err := liveevents.New(liveevents.Options{
		MK8D:      liveevents.NewMKClient(liveevents.KindMK8DCup, mk8d.URL, "mk8dk"),
		Rewards:   splatfest.NewRewardsClient(rw.URL, "rwk"),
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	pub.SetLiveEvents(le)

	b := testBot()
	b.modRoles = map[string]bool{"staff": true}
	b.SetPublisher(pub)
	b.SetLiveEvents(le)
	return b, &published, &cancelled
}

func TestDiscordEventsCommand(t *testing.T) {
	b, published, cancelled := eventsBot(t)
	member := Incoming{AuthorID: "u1", GuildID: "g", ChannelID: "c", Roles: []string{"member"}}
	staff := Incoming{AuthorID: "u9", GuildID: "g", ChannelID: "c", Roles: []string{"staff"}}

	// Public status renders player-friendly titles without internal slugs, raw IDs, or backend errors.
	member.Content = "!pakka events"
	got := strings.Join(dispatchCommand(t, b, member), "\n")
	if !strings.Contains(got, "Weekend Cup") || !strings.Contains(got, "Mario Kart 8 Deluxe Weekend Cup") {
		t.Fatalf("unexpected public status: %q", got)
	}
	if strings.Contains(got, "mk8d_cup") || strings.Contains(got, "9001") || strings.Contains(got, "not configured") {
		t.Fatalf("internal diagnostics leaked to non-staff: %q", got)
	}

	// Staff status retains internal kind slugs and IDs for ops diagnostics.
	staff.Content = "!pakka events"
	staffGot := strings.Join(handle(t, b, staff), "\n")
	if !strings.Contains(staffGot, "Weekend Cup") || !strings.Contains(staffGot, "mk8d_cup") || !strings.Contains(staffGot, "9001") {
		t.Fatalf("unexpected staff status: %q", staffGot)
	}

	// Non-staff refused orchestration subcommands.
	for _, cmd := range []string{"events poll", "events approve x", "events cancel mk8d_cup 9001"} {
		member.Content = "!pakka " + cmd
		if got := strings.Join(dispatchCommand(t, b, member), "\n"); !strings.Contains(got, "staff only") {
			t.Fatalf("%s: %q", cmd, got)
		}
	}

	// Staff dry-run + propose + approve flow.
	staff.Content = `!pakka events dry-run mk8d_cup {"name":"Night Cup"}`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "dry-run OK") || *published != 0 {
		t.Fatalf("dry-run: %q published=%d", got, *published)
	}

	staff.Content = `!pakka events propose mk8d_cup {"name":"Night Cup"}`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "queued draft") || *published != 0 {
		t.Fatalf("propose: %q published=%d", got, *published)
	}
	drafts := b.publisher.Queue().List(publisher.StatusPending)
	if len(drafts) != 1 || drafts[0].Action.Tool != publisher.ToolEventPublish {
		t.Fatalf("drafts: %+v", drafts)
	}

	staff.Content = "!pakka events approve " + drafts[0].ID
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "published live-event draft") || *published != 1 {
		t.Fatalf("approve: %q published=%d", got, *published)
	}

	// Reward preview + propose + approve + cancel.
	staff.Content = `!pakka events reward preview mk8d_cup 9001 badge-mk8d`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "1 eligible") {
		t.Fatalf("reward preview: %q", got)
	}
	staff.Content = `!pakka events reward propose mk8d_cup 9001 badge-mk8d 1 "Weekend Cup"`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "queued draft") {
		t.Fatalf("reward propose: %q", got)
	}
	pending := b.publisher.Queue().List(publisher.StatusPending)
	if len(pending) != 1 || pending[0].Action.Tool != publisher.ToolEventReward {
		t.Fatalf("pending reward drafts: %+v", pending)
	}
	staff.Content = "!pakka events approve " + pending[0].ID
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "granted=1") {
		t.Fatalf("reward approve: %q", got)
	}

	staff.Content = "!pakka events cancel mk8d_cup 9002"
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "cancelled mk8d_cup") || *cancelled != "9002" {
		t.Fatalf("cancel: %q cancelled=%q", got, *cancelled)
	}
}
