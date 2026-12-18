package officialevents

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

func newTestPublisher(t *testing.T, st *store.Store) *publisher.Service {
	t.Helper()
	cfg := publisher.Config{
		Store: st,
		Categories: map[string]bool{
			publisher.CatLiveEvent: true,
		},
	}
	pub, err := publisher.New(cfg, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("publisher.New: %v", err)
	}
	return pub
}

func TestACNHAdapterAndWeeklyApprovalLifecycle(t *testing.T) {
	var dryRuns, delivers int
	var lastEventID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != "secret-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/internal/acbaa/gift-drops" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastEventID, _ = body["event_id"].(string)
			dry, _ := body["dry_run"].(bool)
			if dry {
				dryRuns++
			} else {
				delivers++
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(GiftDropOutcome{
				EventID:            lastEventID,
				Channel:            "message_cards",
				DryRun:             dry,
				CandidateCount:     10,
				EligibleCount:      8,
				DeliveredCount:     map[bool]int{true: 0, false: 8}[dry],
				SkippedOptOutCount: 2,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	pub := newTestPublisher(t, st)
	adapter := NewACNHAdapter(srv.URL, "secret-key")
	svc, err := New(Options{
		Adapters:  []GiftDropAdapter{adapter},
		Publisher: pub,
		Store:     st,
	})
	if err != nil {
		t.Fatalf("officialevents.New: %v", err)
	}
	pub.SetOfficialEvents(svc)

	// Configure a Saturday 12:00 UTC recurring weekend series (48h lead -> drafts Thursday 12:00 UTC).
	_, err = svc.UpsertSeries(WeekendSeries{
		ID:            "acnh-weekend",
		Game:          "acnh",
		Title:         "Pakka Weekend Gift",
		Enabled:       true,
		Weekday:       time.Saturday,
		StartHourUTC:  12,
		DurationHours: 48,
		LeadHours:     48,
		Channel:       "message_cards",
		Header:        "Happy Weekend!",
		Body:          "Here is a special gift from Pakka!",
		Footer:        "From Pakka",
		Rotation: []GiftRotationItem{
			{Title: "Weekend Gift A", ItemID: 0x1c2b},
			{Title: "Weekend Gift B", ItemID: 0x142e},
		},
		Announce: true,
	})
	if err != nil {
		t.Fatalf("UpsertSeries: %v", err)
	}

	// Wednesday 10:00 UTC: outside 48h lead window -> 0 drafts.
	wed := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return wed }
	sum, err := svc.Tick(context.Background(), wed)
	if err != nil {
		t.Fatalf("Tick wed: %v", err)
	}
	if len(sum.Drafted) != 0 || len(sum.Delivered) != 0 {
		t.Fatalf("wed tick should do nothing: %+v", sum)
	}

	// Thursday 13:00 UTC: inside 48h lead window -> auto-drafts into publisher-queue, does NOT deliver yet!
	thu := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return thu }
	sum, err = svc.Tick(context.Background(), thu)
	if err != nil {
		t.Fatalf("Tick thu: %v", err)
	}
	if len(sum.Drafted) != 1 || sum.Drafted[0] != "official:acnh-weekend:2026-W51" {
		t.Fatalf("expected 1 draft for 2026-W51, got %+v", sum)
	}
	if dryRuns != 1 || delivers != 0 {
		t.Fatalf("expected 1 dry-run and 0 delivers before approval, got dry=%d deliver=%d", dryRuns, delivers)
	}

	// Repeating Tick on Thursday does not create a second draft.
	sum2, err := svc.Tick(context.Background(), thu.Add(time.Hour))
	if err != nil {
		t.Fatalf("Tick thu2: %v", err)
	}
	if len(sum2.Drafted) != 0 {
		t.Fatalf("expected idempotent drafting, got %+v", sum2)
	}

	// Staff approves the draft on Friday (before Saturday 12:00 UTC) -> scheduled, not yet delivered!
	fri := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return fri }
	pending := pub.Queue().List(publisher.StatusPending)
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending draft, got %d", len(pending))
	}
	approved, err := pub.Approve(context.Background(), publisher.Staff("tobagin"), pending[0].ID)
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.Result == nil || approved.Result.Status != "scheduled" {
		t.Fatalf("expected scheduled result, got %+v", approved.Result)
	}
	if delivers != 0 {
		t.Fatalf("should not deliver before StartAt, got delivers=%d", delivers)
	}

	// Calendar includes the approved scheduled weekend drop!
	cal := svc.CalendarEntries(fri)
	if len(cal) != 1 || cal[0].ID != "official:acnh-weekend:2026-W51" {
		t.Fatalf("expected calendar entry, got %+v", cal)
	}

	// Saturday 12:00 UTC: Tick executes delivery exactly once!
	sat := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	svc.nowFn = func() time.Time { return sat }
	sumSat, err := svc.Tick(context.Background(), sat)
	if err != nil {
		t.Fatalf("Tick sat: %v", err)
	}
	if len(sumSat.Delivered) != 1 || delivers != 1 {
		t.Fatalf("expected 1 delivery at StartAt, got sum=%+v delivers=%d", sumSat, delivers)
	}

	// Second tick at Saturday 12:05 UTC delivers nothing (already delivered).
	sumSat2, err := svc.Tick(context.Background(), sat.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("Tick sat2: %v", err)
	}
	if len(sumSat2.Delivered) != 0 || delivers != 1 {
		t.Fatalf("expected no duplicate delivery, got sum=%+v delivers=%d", sumSat2, delivers)
	}
}

func TestKillSwitchBlocksScheduledDeliveryAndHostedVisitCalendar(t *testing.T) {
	delivers := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivers++
		_ = json.NewEncoder(w).Encode(GiftDropOutcome{EventID: "ev-1", DeliveredCount: 1})
	}))
	defer srv.Close()

	st, _ := store.OpenFiles(t.TempDir())
	pub := newTestPublisher(t, st)
	svc, _ := New(Options{
		Adapters:  []GiftDropAdapter{NewACNHAdapter(srv.URL, "k")},
		Publisher: pub,
		Store:     st,
	})
	pub.SetOfficialEvents(svc)

	startAt := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	endAt := startAt.Add(24 * time.Hour)
	svc.nowFn = func() time.Time { return startAt.Add(-2 * time.Hour) }

	out, err := pub.Submit(context.Background(), publisher.Staff("tobagin"), publisher.Action{
		Tool:     publisher.ToolOfficialGift,
		Category: publisher.CatLiveEvent,
		EventID:  "official:acnh-kill-test",
		OfficialGift: &publisher.OfficialGiftPlan{
			Game:    "acnh",
			EventID: "official:acnh-kill-test",
			Channel: "message_cards",
			Body:    "Hello!",
			StartAt: &startAt,
			EndAt:   &endAt,
		},
	}, false)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if _, err := pub.Approve(context.Background(), publisher.Staff("tobagin"), out.DraftID); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	// Engage kill switch before StartAt -> delivery must be skipped!
	pub.Kill("staff:tobagin")
	svc.nowFn = func() time.Time { return startAt }
	sum, err := svc.Tick(context.Background(), startAt)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if delivers != 0 || len(sum.Errors) == 0 {
		t.Fatalf("kill switch should block delivery: delivers=%d errors=%v", delivers, sum.Errors)
	}

	// Hosted visit appears in calendar.
	if _, err := svc.SetHostedVisit(HostedVisit{
		Game:     "acnh",
		Title:    "Pakka Island Open House",
		HostCode: "DA-5628-7796-6692",
		StartsAt: startAt,
		EndsAt:   endAt,
	}); err != nil {
		t.Fatalf("SetHostedVisit: %v", err)
	}
	cal := svc.CalendarEntries(startAt)
	foundVisit := false
	for _, ev := range cal {
		if ev.Title == "Pakka Island Open House" {
			foundVisit = true
		}
	}
	if !foundVisit {
		t.Fatalf("expected hosted visit in calendar: %+v", cal)
	}
}
