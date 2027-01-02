package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"pakka/internal/discord"
	"pakka/internal/moderation"
	"pakka/internal/store"
)

type fakeModActor struct {
	roomNames map[string]string
	lastID    string
	lastAct   string
	lastDur   time.Duration
	lastMod   string
	lastNote  string
	result    moderation.Case
	msg       string
	err       error
}

func (f *fakeModActor) ActModeration(id, action string, dur time.Duration, modID, reason string) (moderation.Case, string, error) {
	f.lastID, f.lastAct, f.lastDur, f.lastMod, f.lastNote = id, action, dur, modID, reason
	return f.result, f.msg, f.err
}

func (f *fakeModActor) ResolveRoomName(source, roomID string) string {
	if source == "discord" {
		return f.roomNames[roomID]
	}
	return ""
}

func TestStaffModerationCasesAuthAndList(t *testing.T) {
	st := store.MustFiles(t.TempDir())
	now := time.Now().UTC()
	cases := []moderation.Case{
		{ID: "mod-1", Status: moderation.StatusOpen, Source: "discord", RoomID: "r1", AuthorID: "u1", AuthorName: "alice", Severity: moderation.SeverityMedium, Category: "harassment", CreatedAt: now.Add(-time.Minute)},
		{ID: "mod-2", Status: moderation.StatusBanned, Strike: true, Source: "discord", RoomID: "r2", AuthorID: "u2", AuthorName: "bob", Severity: moderation.SeverityHigh, Category: "piracy", CreatedAt: now},
	}
	if err := st.Doc("mod-cases").Save(cases); err != nil {
		t.Fatal(err)
	}
	modSvc := moderation.New(moderation.Options{Store: st})
	actor := &fakeModActor{roomNames: map[string]string{"r1": "general", "r2": "español"}}
	srv := New(Options{
		Moderation:       modSvc,
		ModActor:         actor,
		TicketsIngestKey: "secret-key",
	})

	// Unauthorized
	req := httptest.NewRequest("GET", "/v1/staff/moderation/cases", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unauth: code=%d cc=%q", w.Code, w.Header().Get("Cache-Control"))
	}

	// List all
	req = httptest.NewRequest("GET", "/v1/staff/moderation/cases", nil)
	req.Header.Set("Authorization", "Bearer secret-key")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list: code=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Cases  []moderation.Case `json:"cases"`
		Counts staffModCounts    `json:"counts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Cases) != 2 || got.Counts.Open != 1 || got.Counts.Banned != 1 || got.Counts.Total != 2 {
		t.Fatalf("unexpected list response: %+v", got)
	}
	if got.Cases[0].ID != "mod-2" || got.Cases[0].RoomName != "español" {
		t.Fatalf("expected newest case enriched with room_name, got %+v", got.Cases[0])
	}

	// Filter open only
	req = httptest.NewRequest("GET", "/v1/staff/moderation/cases?status=open", nil)
	req.Header.Set("Authorization", "Bearer secret-key")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("open filter: code=%d", w.Code)
	}
	got.Cases = nil
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Cases) != 1 || got.Cases[0].ID != "mod-1" || got.Counts.Total != 2 {
		t.Fatalf("unexpected open filter: %+v", got)
	}
}

func TestStaffModerationAction(t *testing.T) {
	modSvc := moderation.New(moderation.Options{Store: store.MustFiles(t.TempDir())})
	actor := &fakeModActor{
		roomNames: map[string]string{"r2": "español"},
		result:    moderation.Case{ID: "mod-2", Status: moderation.StatusReversed, Source: "discord", RoomID: "r2"},
		msg:       "Auto-ban reversed and user unbanned.",
	}
	srv := New(Options{
		Moderation:       modSvc,
		ModActor:         actor,
		TicketsIngestKey: "secret-key",
	})

	body := bytes.NewBufferString(`{"action":"reverse","actor":"@tobagin","reason":"First offence appeal approved"}`)
	req := httptest.NewRequest("POST", "/v1/staff/moderation/cases/mod-2/action", body)
	req.Header.Set("Authorization", "Bearer secret-key")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("action: code=%d body=%s", w.Code, w.Body.String())
	}
	if actor.lastID != "mod-2" || actor.lastAct != "reverse" || actor.lastMod != "@tobagin" {
		t.Fatalf("unexpected actor call: %+v", actor)
	}

	// Silence duration parsing
	body = bytes.NewBufferString(`{"action":"silence","duration":"24h","actor":"@tobagin","reason":"cooldown"}`)
	req = httptest.NewRequest("POST", "/v1/staff/moderation/cases/mod-1/action", body)
	req.Header.Set("Authorization", "Bearer secret-key")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || actor.lastDur != 24*time.Hour {
		t.Fatalf("silence: code=%d dur=%v body=%s", w.Code, actor.lastDur, w.Body.String())
	}

	// Conflict error maps to 409
	actor.err = discord.ErrModConflict
	actor.msg = "A different moderator must confirm this ban."
	body = bytes.NewBufferString(`{"action":"ban","actor":"@tobagin"}`)
	req = httptest.NewRequest("POST", "/v1/staff/moderation/cases/mod-1/action", body)
	req.Header.Set("Authorization", "Bearer secret-key")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d body=%s", w.Code, w.Body.String())
	}
}
