package liveevents

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

type fakeOpenVerse struct {
	mu           sync.Mutex
	posts        []publisher.PostRequest
	missing      map[string]bool
	failPostOnce bool
}

func (f *fakeOpenVerse) Post(_ context.Context, p publisher.PostRequest) (publisher.PostResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPostOnce {
		f.failPostOnce = false
		return publisher.PostResult{}, errors.New("transient post failure")
	}
	f.posts = append(f.posts, p)
	return publisher.PostResult{ID: "post-" + string(rune('0'+len(f.posts))), Created: true}, nil
}

func (f *fakeOpenVerse) EnsureCommunity(_ context.Context, c publisher.CommunityRequest) (publisher.CommunityResult, error) {
	return publisher.CommunityResult{ID: "comm-" + strings.ToLower(strings.ReplaceAll(c.Name, " ", "-"))}, nil
}

func (f *fakeOpenVerse) FindCommunity(_ context.Context, ref publisher.CommunityRef) (publisher.CommunityResult, bool, error) {
	name := ref.Name
	if name == "" {
		name = "community"
	}
	f.mu.Lock()
	miss := f.missing[name]
	f.mu.Unlock()
	if miss {
		return publisher.CommunityResult{}, false, nil
	}
	return publisher.CommunityResult{ID: "comm-" + strings.ToLower(strings.ReplaceAll(name, " ", "-")), Name: name}, true, nil
}

func (f *fakeOpenVerse) DeletePost(_ context.Context, _ string) error { return nil }

func (f *fakeOpenVerse) Top(_ context.Context, _, _ int) ([]publisher.TopPost, error) {
	return nil, nil
}

type liveEventsHarness struct {
	mu sync.Mutex

	s3Phase      string
	mk8Start     time.Time
	mk8End       time.Time
	armsPhase    string
	armsLeader   *int
	validated    map[string]int
	published    map[string]int
	cancelled    map[string]int
	rewardGrants []struct {
		ItemID     string                     `json:"item_id"`
		Kind       string                     `json:"kind"`
		Identities []splatfest.RewardIdentity `json:"identities"`
	}
}

func newHarness(t *testing.T, baseTime time.Time) (*Service, *publisher.Service, *fakeOpenVerse, *liveEventsHarness) {
	t.Helper()
	h := &liveEventsHarness{
		s3Phase:   "scheduled",
		mk8Start:  baseTime.Add(time.Hour),
		mk8End:    baseTime.Add(3 * time.Hour),
		armsPhase: "live",
		validated: map[string]int{},
		published: map[string]int{},
		cancelled: map[string]int{},
	}

	requireKey := func(w http.ResponseWriter, r *http.Request, want string) bool {
		if r.Header.Get("X-Internal-Key") != want {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
		return true
	}

	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/events.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "s3",
				"big_runs": []map[string]any{{
					"id": "br-1", "title": "Wahoo Big Run", "phase": h.s3Phase,
					"start": baseTime.Add(time.Hour), "end": baseTime.Add(24 * time.Hour),
					"shift_id": "20300101000000", "participants": 12, "top_score": 140,
				}},
				"eggstra_works": []map[string]any{{
					"id": "ew-1", "title": "Sockeye Eggstra", "phase": "scheduled",
					"start": baseTime.Add(48 * time.Hour), "end": baseTime.Add(72 * time.Hour),
				}},
				"challenges": []map[string]any{{
					"id": "ch-1", "title": "Too Many Trizookas!", "phase": "live",
					"start": baseTime.Add(-time.Hour), "end": baseTime.Add(time.Hour),
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/events/validate":
			if !requireKey(w, r, "s3-key") {
				return
			}
			var env map[string]any
			_ = json.NewDecoder(r.Body).Decode(&env)
			k, _ := env["kind"].(string)
			h.validated["s3:"+k]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "kind": k})
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/events":
			if !requireKey(w, r, "s3-key") {
				return
			}
			var env map[string]any
			_ = json.NewDecoder(r.Body).Decode(&env)
			k, _ := env["kind"].(string)
			h.published["s3:"+k]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "kind": k})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/events/"):
			if !requireKey(w, r, "s3-key") {
				return
			}
			h.cancelled["s3:"+r.URL.Path]++
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
			if !requireKey(w, r, "s3-key") {
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "s3", "namespace": "switch", "unlinked": 1,
				"participants": []map[string]any{
					{"subject": "0001", "matches": 3, "best_score": 140},
					{"subject": "0002", "matches": 1, "best_score": 90},
				},
			})
		}
	}))
	t.Cleanup(s3Srv.Close)

	mkSrv := func(tag, key string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			defer h.mu.Unlock()
			switch {
			case r.URL.Path == "/api/v1/tournaments":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{
						"id": 9001, "name": tag + " Weekend Cup", "community_code": "123456789012",
						"red_team": "Mario", "blue_team": "Luigi", "team_scores": []int64{420, 380, 0, 0},
						"start": h.mk8Start, "end": h.mk8End, "participants": 24, "season": 3,
					}},
				})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tournaments/9001":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 9001, "name": tag + " Weekend Cup", "community_code": "123456789012",
					"red_team": "Mario", "blue_team": "Luigi", "team_scores": []int64{420, 380, 0, 0},
					"start": h.mk8Start, "end": h.mk8End, "participants": 24, "season": 3,
				})
			case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/tournaments/validate":
				if !requireKey(w, r, key) {
					return
				}
				h.validated[tag]++
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/tournaments":
				if !requireKey(w, r, key) {
					return
				}
				h.published[tag]++
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "tournament": map[string]any{"id": 9001, "name": tag + " Weekend Cup"}})
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/tournaments/"):
				if !requireKey(w, r, key) {
					return
				}
				h.cancelled[tag]++
				_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
				if !requireKey(w, r, key) {
					return
				}
				ns := "switch"
				if tag == "mk8" {
					ns = "wiiu"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"game": tag, "namespace": ns, "event_id": 9001, "season": 3, "unlinked": 0,
					"participants": []map[string]any{
						{"subject": "sub-red-1", "score": 150, "team": 0},
						{"subject": "sub-red-1", "score": 150, "team": 0},
						{"subject": "sub-blue-1", "score": 120, "team": 1},
					},
				})
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	mk8Srv := mkSrv("mk8", "mk8-key")
	mk8dSrv := mkSrv("mk8d", "mk8d-key")

	armsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/fests.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "arms",
				"fests": []map[string]any{{
					"id": 17, "title": "Spring Man vs Ribbon Girl", "phase": h.armsPhase,
					"start": baseTime.Add(-time.Hour), "end": baseTime.Add(time.Hour),
					"fighter_a_name": "Spring Man", "fighter_b_name": "Ribbon Girl",
					"participants": 8, "leader": h.armsLeader,
					"slot_totals": []map[string]any{{"total": 500, "count": 5}, {"total": 350, "count": 3}},
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/fests/validate":
			if !requireKey(w, r, "arms-key") {
				return
			}
			h.validated["arms"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/fests":
			if !requireKey(w, r, "arms-key") {
				return
			}
			h.published["arms"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "fest": map[string]any{"id": 17, "title": "Spring Man vs Ribbon Girl"}})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/fests/"):
			if !requireKey(w, r, "arms-key") {
				return
			}
			h.cancelled["arms"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
			if !requireKey(w, r, "arms-key") {
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "arms", "namespace": "switch", "fest_id": 17,
				"participants": []map[string]any{
					{"subject": "arms-a-1", "team": 0, "points": 210, "submissions": 4},
					{"subject": "arms-b-1", "team": 1, "points": 140, "submissions": 1},
				},
			})
		}
	}))
	t.Cleanup(armsSrv.Close)

	bcatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !requireKey(w, r, "bcat-key") {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/sv/raid/status":
			vf, vu := baseTime.Add(-time.Hour), baseTime.Add(time.Hour)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"packs_configured": true,
				"targets": []map[string]any{
					{"target": "scarlet", "active": true, "event_id": "sv-charizard", "identifier": 202612, "dir": "0100", "valid_from": vf, "valid_until": vu},
					{"target": "violet", "active": true, "event_id": "sv-charizard", "identifier": 202612, "dir": "0100", "valid_from": vf, "valid_until": vu},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/sv/raid/publish":
			if r.URL.Query().Get("dry_run") == "1" {
				h.validated["sv"]++
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dry_run": true, "event_id": "sv-charizard"})
				return
			}
			h.published["sv"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dry_run": false, "event_id": "sv-charizard"})
		case r.Method == http.MethodDelete && r.URL.Path == "/internal/v1/sv/raid":
			h.cancelled["sv"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": map[string]bool{"scarlet": true, "violet": true}})
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/t99/cup/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"active": true, "has_event_dat": true, "event_code": "1447", "phase": "live",
				"cup": map[string]any{"id": 47, "event_code": "1447", "begin_unix": baseTime.Add(-time.Hour).Unix(), "end_unix": baseTime.Add(time.Hour).Unix()},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/t99/cup/publish":
			if r.URL.Query().Get("dry_run") == "1" {
				h.validated["t99"]++
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dry_run": true, "event_code": "1447"})
				return
			}
			h.published["t99"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "dry_run": false, "event_code": "1447", "cup": map[string]any{"id": 47}})
		case r.Method == http.MethodDelete && r.URL.Path == "/internal/v1/t99/cup":
			h.cancelled["t99"]++
			_ = json.NewEncoder(w).Encode(map[string]any{"deleted": true})
		}
	}))
	t.Cleanup(bcatSrv.Close)

	t99Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireKey(w, r, "t99-key") {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"game": "tetris-99", "event_id": 47, "namespace": "switch",
			"participants": []map[string]any{
				{"subject": "00000000000000aa", "rounds": 5},
				{"subject": "00000000000000bb", "rounds": 1},
			},
		})
	}))
	t.Cleanup(t99Srv.Close)

	rewardsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Admin-Key") != "rw-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ItemID     string                     `json:"item_id"`
			Kind       string                     `json:"kind"`
			Identities []splatfest.RewardIdentity `json:"identities"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.mu.Lock()
		h.rewardGrants = append(h.rewardGrants, req)
		h.mu.Unlock()
		results := make([]map[string]any, 0, len(req.Identities))
		for _, id := range req.Identities {
			results = append(results, map[string]any{"namespace": id.Namespace, "subject": id.Subject, "status": "granted"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(rewardsSrv.Close)

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ov := &fakeOpenVerse{}
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatLiveEvent: true, publisher.CatTournament: true},
		OpenVerseURL: "ov", OpenVerseKey: "ok", AdminKey: "ak", Store: st,
	}, ov, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{
		S3:        NewS3Client(s3Srv.URL, "s3-key"),
		MK8:       NewMKClient(KindMK8Cup, mk8Srv.URL, "mk8-key"),
		MK8D:      NewMKClient(KindMK8DCup, mk8dSrv.URL, "mk8d-key"),
		Arms:      NewArmsClient(armsSrv.URL, "arms-key"),
		BCAT:      NewBCATClient(bcatSrv.URL, "bcat-key"),
		T99:       NewT99Client(t99Srv.URL, "t99-key"),
		Rewards:   splatfest.NewRewardsClient(rewardsSrv.URL, "rw-key"),
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.nowFn = func() time.Time { return baseTime }
	pub.SetLiveEvents(svc)
	return svc, pub, ov, h
}

func TestSnapshotAndAllEightKindsLifecycle(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	svc, pub, _, h := newHarness(t, now)
	ctx := context.Background()

	snap, err := svc.Snapshot(ctx, "all")
	if err != nil {
		t.Fatal(err)
	}
	if !snap.CanGrantRewards || len(snap.Kinds) != 8 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	for _, kind := range AllKinds() {
		ks, ok := snap.Kinds[kind]
		if !ok || !ks.Configured || !ks.Reachable || !ks.CanPublish {
			t.Fatalf("kind %s status bad: %+v", kind, ks)
		}
		wantRewards := kind != KindSVTeraRaid
		if ks.CanRewards != wantRewards {
			t.Fatalf("kind %s CanRewards=%v, want %v", kind, ks.CanRewards, wantRewards)
		}
	}
	if len(snap.Kinds[KindSVTeraRaid].Events) != 1 || snap.Kinds[KindSVTeraRaid].Events[0].Extra["targets"] != "scarlet,violet" {
		t.Fatalf("sv merge mismatch: %+v", snap.Kinds[KindSVTeraRaid].Events)
	}

	plans := []publisher.EventPlan{
		{Kind: KindS3BigRun, ID: "br-2", Title: "Inkblot Big Run", Payload: json.RawMessage(`{"stage":103}`)},
		{Kind: KindS3EggstraWork, ID: "ew-2", Payload: json.RawMessage(`{"kind":"eggstra_work","eggstra_work":{"stage":1}}`)},
		{Kind: KindS3Challenge, ID: "ch-2", Payload: json.RawMessage(`{"rule":0}`)},
		{Kind: KindMK8Cup, ID: "9002", Title: "Wii U Cup", Payload: json.RawMessage(`{"name":"Wii U Cup"}`)},
		{Kind: KindMK8DCup, ID: "9003", Title: "Switch Cup", Payload: json.RawMessage(`{}`)},
		{Kind: KindArmsPartyCrash, ID: "18", Title: "Min Min vs Ninjara", Payload: json.RawMessage(`{}`)},
		{Kind: KindSVTeraRaid, ID: "sv-rayquaza", Payload: json.RawMessage(`{"identifier":"AQAAAA=="}`)},
		{Kind: KindT99MaximusCup, ID: "48", Payload: json.RawMessage(`{}`)},
	}

	for _, plan := range plans {
		dry, err := svc.DryRun(ctx, plan)
		if err != nil || !dry.OK {
			t.Fatalf("dry-run %s failed: dry=%+v err=%v", plan.Kind, dry, err)
		}
		out, err := pub.Submit(ctx, publisher.Staff("op"), publisher.Action{
			Tool:      publisher.ToolEventPublish,
			Category:  publisher.EventKindCategory(plan.Kind),
			LiveEvent: &plan,
		}, false)
		if err != nil || out.Mode != "queued" {
			t.Fatalf("submit %s: out=%+v err=%v", plan.Kind, out, err)
		}
		if _, err := pub.Approve(ctx, publisher.Staff("reviewer"), out.DraftID); err != nil {
			t.Fatalf("approve %s: %v", plan.Kind, err)
		}
		if err := svc.Cancel(ctx, "reviewer", plan.Kind, plan.ID); err != nil {
			t.Fatalf("cancel %s: %v", plan.Kind, err)
		}
	}

	for _, wantKey := range []string{"s3:big_run", "s3:eggstra_work", "s3:challenge", "mk8", "mk8d", "arms", "sv", "t99"} {
		if h.validated[wantKey] != 1 || h.published[wantKey] != 1 {
			t.Fatalf("counts for %s: validated=%d published=%d", wantKey, h.validated[wantKey], h.published[wantKey])
		}
	}
	if len(h.cancelled) != 8 || h.cancelled["mk8"] != 1 || h.cancelled["mk8d"] != 1 || h.cancelled["arms"] != 1 || h.cancelled["sv"] != 1 || h.cancelled["t99"] != 1 {
		t.Fatalf("unexpected cancelled map: %+v", h.cancelled)
	}
}

func TestPollOnceTransitions(t *testing.T) {
	base := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	svc, _, ov, h := newHarness(t, base)
	ctx := context.Background()

	// First pass baselines without posting.
	sum, err := svc.PollOnce(ctx, base)
	if err != nil || !sum.Baselined || sum.Posted != 0 {
		t.Fatalf("baseline pass: %+v err=%v", sum, err)
	}
	if len(ov.posts) != 0 {
		t.Fatalf("expected 0 baseline posts, got %+v", ov.posts)
	}

	// Second pass: S3 Big Run scheduled->live; ARMS live->ended with leader; MK8 cup live->ended.
	h.mu.Lock()
	h.s3Phase = "live"
	h.armsPhase = "ended"
	z := 0
	h.armsLeader = &z
	h.mk8Start = base.Add(-2 * time.Hour)
	h.mk8End = base.Add(time.Minute)
	h.mu.Unlock()

	t2 := base.Add(2 * time.Minute)
	sum, err = svc.PollOnce(ctx, t2)
	if err != nil || sum.Baselined || sum.Posted == 0 {
		t.Fatalf("transition pass: %+v err=%v", sum, err)
	}
	if len(ov.posts) < 2 {
		t.Fatalf("expected at least 2 announcements (S3 started, ARMS result), got %+v", ov.posts)
	}
	joined := ""
	for _, p := range ov.posts {
		joined += p.Body + "\n"
	}
	if !strings.Contains(joined, "Wahoo Big Run") || !strings.Contains(joined, "Spring Man") {
		t.Fatalf("expected Big Run start & ARMS winner announcements, got:\n%s", joined)
	}

	// Third pass with no changes posts nothing.
	prev := len(ov.posts)
	sum, err = svc.PollOnce(ctx, t2.Add(time.Minute))
	if err != nil || sum.Posted != 0 || len(ov.posts) != prev {
		t.Fatalf("steady pass posted unexpectedly: %+v", sum)
	}
}

func TestRewardsPreviewAndGrant(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	svc, pub, _, h := newHarness(t, now)
	ctx := context.Background()

	// MK8D cup WinnerOnly=true selects Team Red ("Mario" won 420-380) and deduplicates sub-red-1.
	mkPlan := publisher.EventRewardPlan{
		Kind: KindMK8DCup, EventID: "9001", Season: 3, ItemID: "badge-mk8d-gold",
		WinnerOnly: true, Reason: "MK8D cup winner",
	}
	prev, err := svc.PreviewRewardGrant(ctx, mkPlan)
	if err != nil {
		t.Fatal(err)
	}
	if prev.WinningTeam != "red" || prev.EligibleCount != 2 || !prev.CanGrant {
		t.Fatalf("mk8d preview: %+v", prev)
	}
	out, err := pub.Submit(ctx, publisher.Staff("op"), publisher.Action{
		Tool: publisher.ToolEventReward, Category: publisher.CatTournament, LiveEventReward: &mkPlan,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pub.Approve(ctx, publisher.Staff("rev"), out.DraftID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Result == nil || res.Result.Refs["granted"] != "1" {
		t.Fatalf("expected 1 deduped grant, got %+v", res.Result)
	}

	// ARMS filter by custom fighter name & MinMatches=2.
	armsPrev, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindArmsPartyCrash, EventID: "17", ItemID: "badge-arms", Team: "Spring Man", MinMatches: 2, Reason: "arms",
	})
	if err != nil || armsPrev.EligibleCount != 1 {
		t.Fatalf("arms preview: %+v err=%v", armsPrev, err)
	}

	// S3 Big Run MinMatches=2 & UnlinkedCount.
	s3Prev, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindS3BigRun, EventID: "br-1", ItemID: "badge-s3-br", MinMatches: 2, Reason: "big run",
	})
	if err != nil || s3Prev.UnlinkedCount != 1 || s3Prev.EligibleCount != 1 {
		t.Fatalf("s3 preview: %+v err=%v", s3Prev, err)
	}

	// T99 Maximus Cup MinMatches=3.
	t99Prev, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindT99MaximusCup, EventID: "47", ItemID: "badge-t99", MinMatches: 3, Reason: "maximus",
	})
	if err != nil || t99Prev.EligibleCount != 1 {
		t.Fatalf("t99 preview: %+v err=%v", t99Prev, err)
	}

	// SV Tera Raid rejects cleanly.
	if _, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindSVTeraRaid, EventID: "sv-1", ItemID: "badge-sv", Reason: "sv",
	}); err == nil {
		t.Fatal("expected error for sv_tera_raid reward preview")
	}

	if len(h.rewardGrants) != 1 || len(h.rewardGrants[0].Identities) != 1 || h.rewardGrants[0].Identities[0].Subject != "sub-red-1" {
		t.Fatalf("unexpected reward grant calls: %+v", h.rewardGrants)
	}
}

func TestPollOnceFallbackToAnnouncementsAndRetryOnFailure(t *testing.T) {
	base := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	svc, _, ov, h := newHarness(t, base)
	ctx := context.Background()

	// Baseline pass.
	sum, err := svc.PollOnce(ctx, base)
	if err != nil || !sum.Baselined {
		t.Fatalf("baseline: %+v err=%v", sum, err)
	}

	// Simulate missing "Splatoon 3" OpenVerse community and a transient Post failure on first attempt.
	ov.mu.Lock()
	ov.missing = map[string]bool{"Splatoon 3": true}
	ov.failPostOnce = true
	ov.mu.Unlock()
	h.mu.Lock()
	h.s3Phase = "live"
	h.armsPhase = "ended" // isolate single transition on S3 Big Run
	h.mu.Unlock()
	// Remove other transitions by letting ARMS/MK8 finish cleanly first or just verify S3 Big Run retries!
	// First poll fails once on S3 Big Run and keeps s3_big_run:br-1 out of seen as "live".
	t2 := base.Add(time.Minute)
	sum1, err := svc.PollOnce(ctx, t2)
	if err != nil || len(sum1.Errors) != 1 {
		t.Fatalf("expected 1 transient post error, got %+v err=%v", sum1, err)
	}

	// Second poll retries S3 Big Run cleanly and falls back to "Announcements".
	sum2, err := svc.PollOnce(ctx, t2.Add(time.Minute))
	if err != nil || len(sum2.Errors) != 0 || sum2.Posted != 1 {
		t.Fatalf("expected 1 retry post with 0 errors, got %+v err=%v", sum2, err)
	}
	foundAnnouncements := false
	for _, p := range ov.posts {
		if strings.Contains(p.Body, "Wahoo Big Run") && p.Community.Name == "Announcements" {
			foundAnnouncements = true
		}
	}
	if !foundAnnouncements {
		t.Fatalf("expected fallback to Announcements community, got posts: %+v", ov.posts)
	}
}

func TestMKStatusTeamScoreFormatting(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tournaments" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{
					"id": 1, "name": "Default Team Cup", "community_code": "111122223333",
					"team_scores": []int64{420, 380, 0, 0}, "season": 1,
				},
				{
					"id": 2, "name": "Named Team Cup", "community_code": "222233334444",
					"red_team": "Mario", "blue_team": "Luigi", "team_scores": []int64{150, 210, 0, 0}, "season": 1,
				},
				{
					"id": 3, "name": "Tied Team Cup", "community_code": "333344445555",
					"team_scores": []int64{300, 300, 0, 0}, "season": 1,
				},
				{
					"id": 4, "name": "Zero Team Cup", "community_code": "444455556666",
					"team_scores": []int64{0, 0, 0, 0}, "season": 1,
				},
				{
					"id": 5, "name": "Solo Cup", "community_code": "555566667777",
					"season": 1,
				},
			},
		})
	}))
	defer srv.Close()

	ks, err := NewMKClient(KindMK8DCup, srv.URL, "").Status(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ks.Events) != 5 {
		t.Fatalf("expected 5 events, got %d", len(ks.Events))
	}

	cases := []struct {
		idx    int
		leader string
		winner string
		score  string
	}{
		{0, "Red", "red", "Red 420 - 380 Blue"},
		{1, "Luigi", "blue", "Mario 150 - 210 Luigi"},
		{2, "", "", "Red 300 - 300 Blue"},
		{3, "", "", ""},
		{4, "", "", ""},
	}
	for _, tc := range cases {
		ev := ks.Events[tc.idx]
		if ev.Leader != tc.leader || ev.Extra["winner_team"] != tc.winner || ev.Extra["score"] != tc.score {
			t.Errorf("event %s (%s): leader=%q winner=%q score=%q, want leader=%q winner=%q score=%q",
				ev.ID, ev.Title, ev.Leader, ev.Extra["winner_team"], ev.Extra["score"], tc.leader, tc.winner, tc.score)
		}
	}
}

func TestDecodePayloadMapCommunityCodeNotInjectedAsID(t *testing.T) {
	// EventPlan.Validate copies community_code into plan.ID when id is absent.
	plan := publisher.EventPlan{
		Kind:    KindMK8DCup,
		Title:   "Low Code Cup",
		Payload: json.RawMessage(`{"name":"Low Code Cup","community_code":"000000000001"}`),
	}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	if plan.ID != "000000000001" {
		t.Fatalf("expected Validate to copy community_code into plan.ID, got %q", plan.ID)
	}

	noInject := []struct {
		name  string
		raw   string
		idVal string
	}{
		{"min_uint32_code", `{"community_code":"000000000001"}`, "000000000001"},
		{"max_uint32_code", `{"community_code":"004294967295"}`, "004294967295"},
		{"large_12_digit_code", `{"community_code":"123456789012"}`, "123456789012"},
		{"bare_12_digit_id", `{}`, "000000000001"},
		{"short_matching_code", `{"community_code":"123456"}`, "123456"},
		{"numeric_matching_code", `{"community_code":123456}`, "123456"},
	}
	for _, tc := range noInject {
		m, outID, _, err := decodePayloadMap(json.RawMessage(tc.raw), "id", tc.idVal, true, "name", "Cup")
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if _, has := m["id"]; has {
			t.Errorf("%s: expected id not to be injected, got %#v", tc.name, m["id"])
		}
		if outID != tc.idVal {
			t.Errorf("%s: outID=%q, want %q", tc.name, outID, tc.idVal)
		}
	}

	// Explicit numeric id continues to be injected even alongside a community_code.
	m, outID, _, err := decodePayloadMap(json.RawMessage(`{"community_code":"000000000001"}`), "id", "900001", true, "name", "Cup")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := m["id"].(uint64); !ok || got != 900001 || outID != "900001" {
		t.Fatalf("explicit id: m[id]=%#v outID=%q, want uint64(900001) / 900001", m["id"], outID)
	}

	// Existing numeric id inside payload is preserved untouched.
	m, outID, _, err = decodePayloadMap(json.RawMessage(`{"id":42,"community_code":"000000000001"}`), "id", "000000000001", true, "name", "Cup")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := m["id"].(float64); !ok || got != 42 || outID != "42" {
		t.Fatalf("existing payload id: m[id]=%#v outID=%q, want float64(42) / 42", m["id"], outID)
	}
}

func TestMKRewardGrantUsesTournamentEndpointAndSeason(t *testing.T) {
	var seenQueries []string
	var mu sync.Mutex
	var return404For9001 bool

	mkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		notFound9001 := return404For9001
		if strings.HasPrefix(r.URL.Path, "/api/v1/tournaments/") {
			seenQueries = append(seenQueries, r.URL.RequestURI())
		}
		mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tournaments":
			// Only cup 9001 (current season 3, Red winning) appears in the top-20 list.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{
					"id": 9001, "name": "Weekend Cup", "community_code": "123456789012",
					"red_team": "Mario", "blue_team": "Luigi", "team_scores": []int64{420, 380, 0, 0}, "season": 3,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tournaments/9001":
			if notFound9001 {
				http.NotFound(w, r)
				return
			}
			switch r.URL.Query().Get("season") {
			case "2":
				// Past season 2: Blue won.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 9001, "name": "Weekend Cup", "red_team": "Mario", "blue_team": "Luigi",
					"team_scores": []int64{100, 250, 0, 0}, "season": 2,
				})
			case "1":
				// Past season 1: tied (must NOT fall back to season 3 winner).
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 9001, "name": "Weekend Cup", "red_team": "Mario", "blue_team": "Luigi",
					"team_scores": []int64{200, 200, 0, 0}, "season": 1,
				})
			default:
				http.NotFound(w, r)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tournaments/9999":
			// Beyond top 20 official entries; no season query when Season == 0.
			if r.URL.RawQuery != "" {
				http.Error(w, "unexpected query: "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 9999, "name": "Archive Cup", "red_team": "Peach", "blue_team": "Daisy",
				"team_scores": []int64{50, 90, 0, 0}, "season": 4,
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"game": "mk8d", "namespace": "switch", "unlinked": 0,
				"participants": []map[string]any{
					{"subject": "sub-red", "score": 100, "team": 0},
					{"subject": "sub-blue", "score": 120, "team": 1},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mkSrv.Close()

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatTournament: true},
		OpenVerseURL: "ov", OpenVerseKey: "ok", AdminKey: "ak", Store: st,
	}, &fakeOpenVerse{}, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{
		MK8D:      NewMKClient(KindMK8DCup, mkSrv.URL, "mk8d-key"),
		Rewards:   splatfest.NewRewardsClient("http://rewards.invalid", "rw-key"),
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Past season 2 picks Blue, not season 3's Red.
	prev, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindMK8DCup, EventID: "9001", Season: 2, ItemID: "badge-s2", WinnerOnly: true, Reason: "s2",
	})
	if err != nil {
		t.Fatalf("season 2 preview: %v", err)
	}
	if prev.WinningTeam != "blue" || prev.EligibleCount != 1 || prev.Sample[0].Subject != "sub-blue" {
		t.Fatalf("season 2 preview mismatch: %+v", prev)
	}

	// 2. Cup 9999 beyond top 20 resolves title, custom team name filter, and active winner without ?season=.
	prev, err = svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindMK8DCup, EventID: "9999", ItemID: "badge-9999", Team: "Daisy", Reason: "archive",
	})
	if err != nil {
		t.Fatalf("archive cup preview: %v", err)
	}
	if prev.EventTitle != "Archive Cup" || prev.WinningTeam != "blue" || prev.EligibleCount != 1 || prev.Sample[0].Subject != "sub-blue" {
		t.Fatalf("archive cup preview mismatch: %+v", prev)
	}

	// 3. Tied past season 1 returns no winner rather than falling back to season 3.
	if _, err := svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindMK8DCup, EventID: "9001", Season: 1, ItemID: "badge-s1", WinnerOnly: true, Reason: "s1",
	}); err == nil || !strings.Contains(err.Error(), "no team winner") {
		t.Fatalf("expected no team winner error for tied season 1, got %v", err)
	}

	// 4. 404 on detail endpoint falls back gracefully to Status list.
	mu.Lock()
	return404For9001 = true
	mu.Unlock()
	prev, err = svc.PreviewRewardGrant(ctx, publisher.EventRewardPlan{
		Kind: KindMK8DCup, EventID: "9001", Season: 3, ItemID: "badge-s3", WinnerOnly: true, Reason: "s3",
	})
	if err != nil {
		t.Fatalf("fallback preview: %v", err)
	}
	if prev.WinningTeam != "red" || prev.EventTitle != "Weekend Cup" {
		t.Fatalf("fallback preview mismatch: %+v", prev)
	}

	mu.Lock()
	gotQueries := strings.Join(seenQueries, ",")
	mu.Unlock()
	for _, want := range []string{"/api/v1/tournaments/9001?season=2", "/api/v1/tournaments/9999", "/api/v1/tournaments/9001?season=1"} {
		if !strings.Contains(gotQueries, want) {
			t.Errorf("expected detail request %q in %q", want, gotQueries)
		}
	}
}

func TestBuildEventFactsFallsBackToFriendlyTitle(t *testing.T) {
	cases := []struct {
		name string
		kind string
		ev   EventSummary
		want string
	}{
		{
			name: "empty title on S3 Big Run",
			kind: KindS3BigRun,
			ev:   EventSummary{ID: "br-1", Title: ""},
			want: "Big Run",
		},
		{
			name: "raw BCAT pack dir on SV Tera Raid",
			kind: KindSVTeraRaid,
			ev:   EventSummary{ID: "ev0001", Title: "ev0001", Extra: map[string]string{"dir": "0100"}},
			want: "Tera Raid Battle",
		},
		{
			name: "raw pack_id on SV Tera Raid",
			kind: KindSVTeraRaid,
			ev:   EventSummary{ID: "sv-charizard", Title: "sv-charizard", Extra: map[string]string{"pack_id": "sv-charizard"}},
			want: "Tera Raid Battle",
		},
		{
			name: "numeric dir on SV Tera Raid",
			kind: KindSVTeraRaid,
			ev:   EventSummary{ID: "0100", Title: "0100"},
			want: "Tera Raid Battle",
		},
		{
			name: "raw hash ID on T99 Maximus Cup",
			kind: KindT99MaximusCup,
			ev:   EventSummary{ID: "47", Title: "#47"},
			want: "Maximus Cup",
		},
		{
			name: "friendly title preserved",
			kind: KindS3BigRun,
			ev:   EventSummary{ID: "br-1", Title: "Wahoo Big Run"},
			want: "Wahoo Big Run",
		},
	}
	for _, tc := range cases {
		meta, _ := MetaFor(tc.kind)
		facts := buildEventFacts(meta, tc.ev, "started")
		if got := facts["event"]; got != tc.want {
			t.Errorf("%s: event=%q, want %q", tc.name, got, tc.want)
		}
	}
}
