package discord

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/agy"
	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

func splatfestBot(t *testing.T) (*Bot, *int, *string) {
	t.Helper()
	published := 0
	s3Deleted := ""
	now := time.Date(2030, 1, 5, 12, 0, 0, 0, time.UTC)

	openSplat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"fests":    []map[string]any{{"festId": 2101, "matches": 10, "players": 6}},
			"selected": 2101,
			"judd": map[string]any{
				"festId": 2101, "matches": 10, "players": 6, "leader": 0,
				"teams": []map[string]any{
					{"team": 0, "players": 3, "matches": 10, "wins": 7, "winPercent": 70.0},
					{"team": 1, "players": 3, "matches": 10, "wins": 3, "winPercent": 30.0},
				},
			},
			"schedule": map[string]any{
				"id": 2101, "start": "2030-01-05T10:00:00Z", "end": "2030-01-06T10:00:00Z",
				"result": "2030-01-06T11:00:00Z", "stages": []int{1, 7, 8}, "teams": []string{"Ice Cream", "Cake"},
			},
		})
	}))
	t.Cleanup(openSplat.Close)

	rot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/festival/current":
			_, _ = w.Write([]byte(`{"current":null}`))
		case "/internal/v1/festival/dry-run":
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":true,"id":2102,"bytes":1000,"sha256":"abc123456789"}`))
		case "/internal/v1/festival/publish":
			published++
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":false,"id":2102,"data_ids":{"app1":"55"}}`))
		}
	}))
	t.Cleanup(rot.Close)

	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/fests.json":
			_, _ = w.Write([]byte(`{"game":"s3","fests":[]}`))
		case r.URL.Path == "/internal/v1/fests/JUEA-00201/participants":
			_, _ = w.Write([]byte(`{"game":"s3","fest_id":"JUEA-00201","namespace":"switch","participants":[{"subject":"001122","team":"alpha","matches":2}]}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/fests/"):
			s3Deleted = strings.TrimPrefix(r.URL.Path, "/internal/v1/fests/")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		}
	}))
	t.Cleanup(s3.Close)

	bcat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/s2/festival/current":
			_, _ = w.Write([]byte(`{"festival":null}`))
		case "/internal/v1/s2/festival/dry-run":
			_, _ = w.Write([]byte(`{"ok":true,"bytes":512,"sha256":"deadbeef"}`))
		}
	}))
	t.Cleanup(bcat.Close)

	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"status":"granted"}],"unknown":[]}`))
	}))
	t.Cleanup(rw.Close)

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ov := &discordOV{}
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatSplatfest: true},
		OpenVerseURL: "x", OpenVerseKey: "k", Store: st,
	}, ov, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	sf, err := splatfest.New(splatfest.Options{
		S1:        splatfest.NewS1Client(openSplat.URL, "", rot.URL, "rk"),
		S2:        splatfest.NewS2Client("").WithPublish(bcat.URL, "s2k"),
		S3:        splatfest.NewS3Client(s3.URL, "sk"),
		Rewards:   splatfest.NewRewardsClient(rw.URL, "rwk"),
		Publisher: pub,
		Store:     st,
		Log:       log,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	pub.SetSplatfest(sf)

	b := testBot()
	b.modRoles = map[string]bool{"staff": true}
	b.SetPublisher(pub)
	b.SetSplatfest(sf)
	return b, &published, &s3Deleted
}

func TestSplatfestDiscordStatusAndStaffWorkflow(t *testing.T) {
	b, published, s3Deleted := splatfestBot(t)

	// Non-staff can read status (without raw internal IDs), refused on mutations.
	member := Incoming{AuthorID: "u1", GuildID: "g", ChannelID: "c", Roles: []string{"member"}}
	member.Content = "!pakka splatfest s1"
	got := strings.Join(dispatchCommand(t, b, member), "\n")
	if !strings.Contains(got, "Ice Cream vs Cake") || !strings.Contains(got, "leading: **Ice Cream**") {
		t.Fatalf("status: %q", got)
	}
	if strings.Contains(got, "`2101`") || strings.Contains(got, "PAKKA_SPLATFEST_") {
		t.Fatalf("internal details leaked to non-staff: %q", got)
	}
	for _, cmd := range []string{"splatfest results", "splatfest poll", "splatfest approve x", "splatfest cancel s3 F1"} {
		member.Content = "!pakka " + cmd
		if got := strings.Join(dispatchCommand(t, b, member), "\n"); !strings.Contains(got, "staff only") {
			t.Fatalf("%s: %q", cmd, got)
		}
	}

	staff := Incoming{AuthorID: "u9", GuildID: "g", ChannelID: "c", Roles: []string{"staff"}}

	// Quoted team names in dry-run + propose.
	staff.Content = `!pakka splatfest dry-run s1 2102 "Ice Cream" "Cake" 1,7,8 2030-02-01T00:00:00Z 2030-02-02T00:00:00Z 2030-02-03T00:00:00Z 2030-02-03T01:00:00Z`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "dry-run OK") || *published != 0 {
		t.Fatalf("dry-run: %q published=%d", got, *published)
	}

	staff.Content = `!pakka splatfest propose s1 2102 "Ice Cream" "Cake" 1,7,8 2030-02-01T00:00:00Z 2030-02-02T00:00:00Z 2030-02-03T00:00:00Z 2030-02-03T01:00:00Z`
	got = strings.Join(handle(t, b, staff), "\n")
	if !strings.Contains(got, "queued draft") || *published != 0 {
		t.Fatalf("propose: %q published=%d", got, *published)
	}

	// Extract draft id from "`<id>`".
	drafts := b.publisher.Queue().List(publisher.StatusPending)
	if len(drafts) != 1 {
		t.Fatalf("expected 1 draft, got %d", len(drafts))
	}

	staff.Content = "!pakka splatfest approve " + drafts[0].ID
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "published Splatfest draft") || *published != 1 {
		t.Fatalf("approve: %q published=%d", got, *published)
	}

	staff.Content = "!pakka splatfest results s1"
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "70.0%") {
		t.Fatalf("results: %q", got)
	}

	staff.Content = "!pakka splatfest cancel s3 JUEA-00201"
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "cancelled") || *s3Deleted != "JUEA-00201" {
		t.Fatalf("cancel: %q deleted=%q", got, *s3Deleted)
	}

	staff.Content = `!pakka splatfest dry-run s2 15 "Cats" "Dogs" 2030-03-01T00:00:00Z 2030-03-02T00:00:00Z 2030-03-03T00:00:00Z 2030-03-03T01:00:00Z`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "dry-run OK (`s2` #15)") {
		t.Fatalf("s2 dry-run: %q", got)
	}

	staff.Content = `!pakka splatfest reward preview s3 JUEA-00201 badge-event-first-splatfest 1 "Participated"`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "1 eligible") {
		t.Fatalf("reward preview: %q", got)
	}
	staff.Content = `!pakka splatfest reward propose s3 JUEA-00201 badge-event-first-splatfest 1 "Participated"`
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "queued draft") {
		t.Fatalf("reward propose: %q", got)
	}
	pending := b.publisher.Queue().List(publisher.StatusPending)
	if len(pending) != 1 {
		t.Fatalf("expected 1 reward draft, got %d", len(pending))
	}
	staff.Content = "!pakka splatfest approve " + pending[0].ID
	if got := strings.Join(handle(t, b, staff), "\n"); !strings.Contains(got, "granted=1") {
		t.Fatalf("reward approve: %q", got)
	}

	// Agent splatfest_status tool works cleanly.
	ag := &Agent{sf: b.splatfest, pub: b.publisher}
	out := ag.executeTool(context.Background(), agy.ToolCall{Function: agy.FunctionCall{Name: "splatfest_status", Arguments: `{"game":"s1"}`}})
	if !strings.Contains(out, "Ice Cream") {
		t.Fatalf("agent splatfest_status: %s", out)
	}
}

type stubSplatfestAdmin struct {
	snap splatfest.Snapshot
}

func (s stubSplatfestAdmin) Snapshot(context.Context, string) (splatfest.Snapshot, error) {
	return s.snap, nil
}
func (s stubSplatfestAdmin) DryRun(context.Context, publisher.SplatfestPlan) (splatfest.DryRunResult, error) {
	return splatfest.DryRunResult{}, nil
}
func (s stubSplatfestAdmin) PreviewRewardGrant(context.Context, publisher.SplatfestRewardPlan) (splatfest.RewardGrantPreview, error) {
	return splatfest.RewardGrantPreview{}, nil
}
func (s stubSplatfestAdmin) PollOnce(context.Context, time.Time) (splatfest.PollSummary, error) {
	return splatfest.PollSummary{}, nil
}
func (s stubSplatfestAdmin) CancelS3(context.Context, string, string) error { return nil }

func TestSplatfestStatusHidesDiagnosticsFromNonStaff(t *testing.T) {
	b := testBot()
	b.modRoles = map[string]bool{"staff": true}
	b.SetSplatfest(stubSplatfestAdmin{
		snap: splatfest.Snapshot{
			Games: map[string]splatfest.GameSnapshot{
				"s1": {
					Game: "s1", Label: "Splatoon (Wii U)", Configured: true, Reachable: false,
					Error: "opensplat: connection refused",
				},
				"s2": {
					Game: "s2", Label: "Splatoon 2 (Switch)", Configured: true, Reachable: true,
					PublishNote: "Set PAKKA_SPLATFEST_S2_PUBLISH_URL and PAKKA_SPLATFEST_S2_PUBLISH_KEY (matching BCAT_S2_FEST_ADMIN_KEY).",
				},
				"s3": {
					Game: "s3", Label: "Splatoon 3 (Switch)", Configured: true, Reachable: true,
					Current: &splatfest.FestStatus{
						Game: "s3", ID: "JUEA-00201", Title: "Splatoon 3 Splatfest", Phase: "announced",
						Teams: []splatfest.TeamStatus{{Name: "alpha", Participants: 2}, {Name: "bravo", Participants: 1}},
					},
					PublishNote: "Set PAKKA_SPLATFEST_S3_ADMIN_KEY (matching NPLN_FEST_ADMIN_KEY).",
				},
			},
		},
	})

	member := Incoming{AuthorID: "u1", GuildID: "g", ChannelID: "c", Roles: []string{"member"}, Content: "!pakka splatfest status"}
	playerOut := strings.Join(dispatchCommand(t, b, member), "\n")
	for _, forbidden := range []string{"opensplat:", "BCAT_S2_FEST_ADMIN_KEY", "NPLN_FEST_ADMIN_KEY", "PAKKA_SPLATFEST_", "JUEA-00201", "alpha"} {
		if strings.Contains(playerOut, forbidden) {
			t.Fatalf("player status leaked %q: %q", forbidden, playerOut)
		}
	}
	if !strings.Contains(playerOut, "temporarily unavailable") {
		t.Fatalf("expected friendly unavailable text for player, got %q", playerOut)
	}

	staff := Incoming{AuthorID: "u9", GuildID: "g", ChannelID: "c", Roles: []string{"staff"}, Content: "!pakka splatfest status"}
	staffOut := strings.Join(handle(t, b, staff), "\n")
	for _, want := range []string{"opensplat:", "BCAT_S2_FEST_ADMIN_KEY", "NPLN_FEST_ADMIN_KEY", "JUEA-00201"} {
		if !strings.Contains(staffOut, want) {
			t.Fatalf("staff status missing %q: %q", want, staffOut)
		}
	}
}
