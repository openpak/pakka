package splatfest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

type fakeOV struct {
	mu          sync.Mutex
	posts       []publisher.PostRequest
	communities map[string]publisher.CommunityResult
}

func (f *fakeOV) Post(_ context.Context, p publisher.PostRequest) (publisher.PostResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, old := range f.posts {
		if old.EventID == p.EventID {
			return publisher.PostResult{ID: "p", URL: "https://verse.test/posts/p", CommunityID: p.Community.ID, Created: false}, nil
		}
	}
	f.posts = append(f.posts, p)
	return publisher.PostResult{ID: "p", URL: "https://verse.test/posts/p", CommunityID: p.Community.ID, Created: true}, nil
}
func (f *fakeOV) EnsureCommunity(context.Context, publisher.CommunityRequest) (publisher.CommunityResult, error) {
	return publisher.CommunityResult{}, nil
}
func (f *fakeOV) FindCommunity(_ context.Context, ref publisher.CommunityRef) (publisher.CommunityResult, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.communities[ref.Name]
	return c, ok, nil
}
func (f *fakeOV) DeletePost(context.Context, string) error { return nil }
func (f *fakeOV) Top(context.Context, int, int) ([]publisher.TopPost, error) {
	return nil, nil
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestSnapshotClientsDryRunPublishCancel(t *testing.T) {
	now := time.Date(2030, 1, 5, 12, 0, 0, 0, time.UTC)

	openSplat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"fests":    []map[string]any{{"festId": 2101, "matches": 14, "players": 8}},
			"selected": 2101,
			"judd": map[string]any{
				"festId": 2101, "matches": 14, "players": 8, "leader": 0,
				"teams": []map[string]any{
					{"team": 0, "players": 4, "matches": 14, "wins": 9, "winPercent": 64.3},
					{"team": 1, "players": 4, "matches": 14, "wins": 5, "winPercent": 35.7},
				},
			},
			"schedule": map[string]any{
				"id": 2101, "start": "2030-01-05T10:00:00Z", "end": "2030-01-06T10:00:00Z",
				"result": "2030-01-06T11:00:00Z", "stages": []int{1, 7, 8}, "teams": []string{"Dawn", "Dusk"},
			},
		})
	}))
	defer openSplat.Close()

	var rotCalls []string
	rot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != "rot-key" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		rotCalls = append(rotCalls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/internal/v1/festival/current":
			_, _ = w.Write([]byte(`{"current":null}`))
		case "/internal/v1/festival/dry-run":
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":true,"id":2101,"bytes":1234,"sha256":"abcdef1234567890"}`))
		case "/internal/v1/festival/publish":
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":false,"id":2101,"data_ids":{"app1":"11"}}`))
		}
	}))
	defer rot.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"game":"s2","fests":[{"id":9,"participants":3,"team_participants":[2,1,0],"team_scores":[900,400,0],"leader":0}]}`))
	}))
	defer s2.Close()

	var s3Deleted string
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/fests.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "s3",
				"fests": []map[string]any{{
					"id": "JUEA-00201", "state": "announced", "regions": []string{"us"},
					"game_data": "juea-ability", "game_data_revision": "rev1",
					"teams": []string{"alpha", "bravo", "charlie"},
					"times": map[string]any{
						"open":  now.Add(-time.Hour),
						"start": now.Add(time.Hour),
						"mid":   now.Add(12 * time.Hour),
						"end":   now.Add(24 * time.Hour),
						"close": now.Add(30 * time.Hour),
					},
					"entries_per_team": map[string]int{"alpha": 5, "bravo": 3},
				}},
			})
		case r.URL.Path == "/internal/v1/fests/validate" || r.URL.Path == "/internal/v1/fests":
			if r.Header.Get("X-Internal-Key") != "s3-key" {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasPrefix(r.URL.Path, "/internal/v1/fests/") && r.Method == http.MethodDelete:
			if r.Header.Get("X-Internal-Key") != "s3-key" {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			s3Deleted = strings.TrimPrefix(r.URL.Path, "/internal/v1/fests/")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		}
	}))
	defer s3.Close()

	ov := &fakeOV{communities: map[string]publisher.CommunityResult{"Splatoon": {ID: "c-s1", Name: "Splatoon"}}}
	pub, err := publisher.New(publisher.Config{
		Categories: map[string]bool{publisher.CatSplatfest: true}, OpenVerseURL: "x", OpenVerseKey: "k",
	}, ov, nil, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{
		S1:        NewS1Client(openSplat.URL, "", rot.URL, "rot-key"),
		S2:        NewS2Client(s2.URL),
		S3:        NewS3Client(s3.URL, "s3-key"),
		Publisher: pub,
		Store:     store.MustFiles(t.TempDir()),
		Log:       quietLog(),
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	pub.SetSplatfest(svc)

	snap, err := svc.Snapshot(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Games["s1"].Reachable || snap.Games["s1"].Current.LeaderName != "Dawn" || snap.Games["s1"].Current.Phase != "live" {
		t.Fatalf("s1 snapshot: %+v", snap.Games["s1"])
	}
	if !snap.Games["s2"].Reachable || snap.Games["s2"].CanPublish || snap.Games["s2"].Current.TotalParticipants != 3 {
		t.Fatalf("s2 snapshot: %+v", snap.Games["s2"])
	}
	if !snap.Games["s3"].Reachable || !snap.Games["s3"].CanPublish || snap.Games["s3"].Current.TotalParticipants != 8 {
		t.Fatalf("s3 snapshot: %+v", snap.Games["s3"])
	}

	resAt := now.Add(25 * time.Hour)
	s1Plan := publisher.SplatfestPlan{
		Game: "s1", ID: "2101", Teams: []string{"Dawn", "Dusk"}, Stages: []int{1, 7, 8},
		Announce: now.Add(-time.Hour), Start: now.Add(time.Hour), End: now.Add(24 * time.Hour), Result: &resAt,
	}
	dry, err := svc.DryRun(context.Background(), s1Plan)
	if err != nil || !dry.OK || dry.Bytes != 1234 {
		t.Fatalf("dry run: %+v err=%v", dry, err)
	}
	pubRes, err := svc.Publish(context.Background(), s1Plan)
	if err != nil || pubRes.Status != "published" {
		t.Fatalf("publish: %+v err=%v", pubRes, err)
	}
	if len(rotCalls) < 3 {
		t.Fatalf("rotCalls: %v", rotCalls)
	}

	mid := now.Add(12 * time.Hour)
	cls := now.Add(30 * time.Hour)
	s3Plan := publisher.SplatfestPlan{
		Game: "s3", ID: "JUEA-00201", Teams: []string{"alpha", "bravo", "charlie"},
		GameData: "juea-ability", GameDataRevision: "rev1",
		Announce: now.Add(-time.Hour), Start: now.Add(time.Hour), Mid: &mid, End: now.Add(24 * time.Hour), Close: &cls,
	}
	if dry3, err := svc.DryRun(context.Background(), s3Plan); err != nil || !dry3.OK {
		t.Fatalf("s3 dry-run: %+v %v", dry3, err)
	}
	if err := svc.CancelS3(context.Background(), "staff:alice", "JUEA-00201"); err != nil || s3Deleted != "JUEA-00201" {
		t.Fatalf("cancel s3: %v deleted=%q", err, s3Deleted)
	}
	if entries := pub.Audit().Recent(5); len(entries) == 0 || entries[len(entries)-1].Event != "s3_cancelled" {
		t.Fatalf("expected audit entry for cancel: %+v", entries)
	}
}

func TestWatcherBaselineLifecycleDedupeAndZeroMatchSafety(t *testing.T) {
	now := time.Date(2030, 1, 5, 8, 0, 0, 0, time.UTC)
	phase := "announced"
	matches := 0
	var leader *int

	openSplat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch phase {
		case "pre":
			_ = json.NewEncoder(w).Encode(map[string]any{"fests": []any{}, "schedule": nil, "judd": nil})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fests":    []map[string]any{{"festId": 2101, "matches": matches, "players": 2}},
				"selected": 2101,
				"judd": map[string]any{
					"festId": 2101, "matches": matches, "players": 2, "leader": leader,
					"teams": []map[string]any{
						{"team": 0, "players": 1, "matches": matches, "wins": matches, "winPercent": 100.0},
						{"team": 1, "players": 1, "matches": matches, "wins": 0, "winPercent": 0.0},
					},
				},
				"schedule": map[string]any{
					"id": 2101, "start": "2030-01-05T10:00:00Z", "end": "2030-01-06T10:00:00Z",
					"result": "2030-01-06T11:00:00Z", "stages": []int{1, 7, 8}, "teams": []string{"Dawn", "Dusk"},
				},
			})
		}
	}))
	defer openSplat.Close()

	stateDir := t.TempDir()
	st := store.MustFiles(stateDir)
	ov := &fakeOV{communities: map[string]publisher.CommunityResult{"Splatoon": {ID: "c-s1", Name: "Splatoon"}}}
	pub, err := publisher.New(publisher.Config{
		Categories: map[string]bool{publisher.CatSplatfest: true}, OpenVerseURL: "x", OpenVerseKey: "k", Store: st,
	}, ov, nil, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	var discordMsgs []string
	svc, err := New(Options{
		S1:              NewS1Client(openSplat.URL, "", "", ""),
		Publisher:       pub,
		Store:           st,
		Announce:        func(ch, msg string) error { discordMsgs = append(discordMsgs, ch+":"+msg); return nil },
		AnnounceChannel: "ann",
		AlertsChannel:   "alerts",
		Log:             quietLog(),
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// First poll baselines silently even when an announced fest is already active!
	sum, err := svc.PollOnce(context.Background(), now)
	if err != nil || !sum.Baselined || sum.Posted != 0 || len(discordMsgs) != 0 || len(ov.posts) != 0 {
		t.Fatalf("baseline: %+v err=%v discord=%v ov=%v", sum, err, discordMsgs, ov.posts)
	}

	// Advance into live phase: posts started once across OpenVerse and Discord.
	phase = "live"
	now = time.Date(2030, 1, 5, 11, 0, 0, 0, time.UTC)
	sum, err = svc.PollOnce(context.Background(), now)
	if err != nil || sum.Posted != 1 || len(ov.posts) != 1 || len(discordMsgs) != 1 {
		t.Fatalf("live: %+v err=%v ov=%v discord=%v", sum, err, ov.posts, discordMsgs)
	}
	if ov.posts[0].Community.ID != "c-s1" || !strings.Contains(discordMsgs[0], "ann:**Splatoon (Wii U) Splatfest live now:** Dawn vs Dusk") {
		t.Fatalf("unexpected post: ov=%+v discord=%v", ov.posts[0], discordMsgs[0])
	}

	// Re-open service from persisted store -> does NOT repost started!
	svc2, err := New(Options{
		S1: NewS1Client(openSplat.URL, "", "", ""), Publisher: pub, Store: store.MustFiles(stateDir),
		Announce:        func(ch, msg string) error { discordMsgs = append(discordMsgs, ch+":"+msg); return nil },
		AnnounceChannel: "ann", AlertsChannel: "alerts", Log: quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum, err := svc2.PollOnce(context.Background(), now); err != nil || sum.Posted != 0 || len(discordMsgs) != 1 {
		t.Fatalf("restart dedupe failed: %+v discord=%v", sum, discordMsgs)
	}

	// Advance past Result with 0 matches: must alert staff instead of inventing a winner.
	now = time.Date(2030, 1, 6, 11, 5, 0, 0, time.UTC)
	sum, err = svc2.PollOnce(context.Background(), now)
	if err != nil || sum.Posted != 0 || len(ov.posts) != 1 || len(discordMsgs) != 2 || !strings.HasPrefix(discordMsgs[1], "alerts:") {
		t.Fatalf("zero-match result handling: %+v ov=%d discord=%v", sum, len(ov.posts), discordMsgs)
	}
}

func TestS2PublishAndRewardGrantsAcrossGames(t *testing.T) {
	now := time.Date(2030, 5, 1, 12, 0, 0, 0, time.UTC)
	var bcatPublished int
	bcatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != "s2pub" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/internal/v1/s2/festival/current":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"festival": map[string]any{
					"id": 9,
					"teams": []map[string]any{
						{"index": 0, "name": "Ketchup"},
						{"index": 1, "name": "Mayo"},
					},
					"announce": "2030-05-01T10:00:00Z",
					"start":    "2030-05-02T10:00:00Z",
					"end":      "2030-05-03T10:00:00Z",
					"result":   "2030-05-03T11:00:00Z",
				},
			})
		case "/internal/v1/s2/festival/dry-run":
			_, _ = w.Write([]byte(`{"ok":true,"bytes":2048,"sha256":"feedface"}`))
		case "/internal/v1/s2/festival/publish":
			bcatPublished++
			_, _ = w.Write([]byte(`{"ok":true,"bytes":2048,"sha256":"feedface"}`))
		}
	}))
	defer bcatSrv.Close()

	s2Nex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/fests.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "s2",
				"fests": []map[string]any{{
					"id": 9, "participants": 3, "team_participants": []int{2, 1, 0}, "team_scores": []int{600, 300, 0}, "leader": 0,
				}},
			})
		case "/internal/v1/fests/9/participants":
			if r.Header.Get("X-Internal-Key") != "s2int" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "s2", "fest_id": 9, "namespace": "switch",
				"participants": []map[string]any{
					{"subject": "0000000000000001", "team": 0, "matches": 4, "voted": true},
					{"subject": "0000000000000002", "team": 0, "matches": 1, "voted": true},
					{"subject": "0000000000000003", "team": 1, "matches": 2, "voted": true},
				},
			})
		}
	}))
	defer s2Nex.Close()

	var grantReqs []struct {
		Actor      string `json:"-"`
		Kind       string `json:"kind"`
		ItemID     string `json:"item_id"`
		Reason     string `json:"reason"`
		Identities []struct {
			Namespace string `json:"namespace"`
			Subject   string `json:"subject"`
		} `json:"identities"`
	}
	rewardsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Admin-Key") != "rwkey" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in struct {
			Kind       string `json:"kind"`
			ItemID     string `json:"item_id"`
			Reason     string `json:"reason"`
			Identities []struct {
				Namespace string `json:"namespace"`
				Subject   string `json:"subject"`
			} `json:"identities"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		grantReqs = append(grantReqs, struct {
			Actor      string `json:"-"`
			Kind       string `json:"kind"`
			ItemID     string `json:"item_id"`
			Reason     string `json:"reason"`
			Identities []struct {
				Namespace string `json:"namespace"`
				Subject   string `json:"subject"`
			} `json:"identities"`
		}{Actor: r.Header.Get("X-Admin-Actor"), Kind: in.Kind, ItemID: in.ItemID, Reason: in.Reason, Identities: in.Identities})
		var results []map[string]string
		for range in.Identities {
			results = append(results, map[string]string{"status": "granted"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "unknown": []string{}})
	}))
	defer rewardsSrv.Close()

	st := store.MustFiles(t.TempDir())
	svc, err := New(Options{
		S2:      NewS2Client(s2Nex.URL).WithPublish(bcatSrv.URL, "s2pub").WithInternalKey("s2int"),
		Rewards: NewRewardsClient(rewardsSrv.URL, "rwkey"),
		Store:   st,
		Log:     quietLog(),
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	snap, err := svc.Snapshot(context.Background(), "s2")
	if err != nil {
		t.Fatal(err)
	}
	if !snap.CanGrantRewards || !snap.Games["s2"].CanPublish || !snap.Games["s2"].CanReadParticipants || snap.Games["s2"].Current.Title != "Ketchup vs Mayo" {
		t.Fatalf("unexpected s2 snapshot: %+v", snap)
	}

	resAt := now.Add(48 * time.Hour)
	plan := publisher.SplatfestPlan{
		Game: "s2", ID: "10", Teams: []string{"Ketchup", "Mayo"},
		Announce: now.Add(-time.Hour), Start: now.Add(time.Hour), End: now.Add(24 * time.Hour), Result: &resAt,
	}
	if dry, err := svc.DryRun(context.Background(), plan); err != nil || !dry.OK || dry.Bytes != 2048 || bcatPublished != 0 {
		t.Fatalf("s2 dry-run: %+v err=%v pub=%d", dry, err, bcatPublished)
	}
	if pub, err := svc.Publish(context.Background(), plan); err != nil || pub.Status != "published" || bcatPublished != 1 {
		t.Fatalf("s2 publish: %+v err=%v pub=%d", pub, err, bcatPublished)
	}

	prev, err := svc.PreviewRewardGrant(context.Background(), publisher.SplatfestRewardPlan{
		Game: "s2", FestID: "9", ItemID: "badge-event-first-splatfest", MinMatches: 2, WinnerOnly: true, Reason: "S2 Ketchup winners",
	})
	if err != nil || prev.TotalParticipants != 3 || prev.EligibleCount != 1 || prev.Sample[0].Subject != "0000000000000001" {
		t.Fatalf("unexpected reward preview: %+v err=%v", prev, err)
	}
	res, err := svc.GrantRewards(context.Background(), "staff:alice", prev.Plan)
	if err != nil || res.Refs["granted"] != "1" || len(grantReqs) != 1 || grantReqs[0].Actor != "staff:alice" {
		t.Fatalf("unexpected reward grant: res=%+v err=%v reqs=%+v", res, err, grantReqs)
	}
}

func TestS3AnnouncementsPreferFriendlyTitlesOverRawIDs(t *testing.T) {
	now := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(2 * time.Hour)
	end := now.Add(26 * time.Hour)

	svc := &Service{}
	snap := Snapshot{
		Games: map[string]GameSnapshot{
			"s3": {
				Game:      "s3",
				Label:     "Splatoon 3 (Switch)",
				Reachable: true,
				Fests: []FestStatus{
					{
						Game: "s3", ID: "JUEA-00201", Title: "Splatoon 3 Splatfest", Phase: "announced",
						Start: &start, End: &end,
						Teams: []TeamStatus{{Name: "alpha"}, {Name: "bravo"}, {Name: "charlie"}},
					},
					{
						Game: "s3", ID: "JUEA-00202", Title: "Snow vs Fire", Phase: "live",
						Start: &start, End: &end,
						Teams: []TeamStatus{{Name: "Snow"}, {Name: "Fire"}},
					},
					{
						Game: "s3", ID: "JUEA-00203", Title: "JUEA-00203", Phase: "halftime",
						LeaderName: "alpha",
					},
				},
			},
		},
	}

	events := svc.collectEvents(snap, now)
	if len(events) != 2 {
		t.Fatalf("expected 2 events (halftime with placeholder leader skipped), got %d: %+v", len(events), events)
	}
	for _, ev := range events {
		if strings.Contains(ev.discordMsg, "JUEA-") || strings.Contains(ev.discordMsg, "alpha") || strings.Contains(ev.discordMsg, "bravo") {
			t.Errorf("raw ID or placeholder leaked in discordMsg: %q", ev.discordMsg)
		}
		if strings.Contains(ev.facts["event"], "JUEA-") || strings.Contains(ev.facts["teams"], "alpha") {
			t.Errorf("raw ID or placeholder leaked in facts: %+v", ev.facts)
		}
	}
	if events[0].facts["event"] != "Splatoon 3 Splatfest" || events[0].facts["teams"] != "" {
		t.Errorf("placeholder fest facts: %+v", events[0].facts)
	}
	if events[1].facts["event"] != "Snow vs Fire" || !strings.Contains(events[1].discordMsg, "Snow vs Fire") {
		t.Errorf("named fest event: %+v", events[1])
	}
}
