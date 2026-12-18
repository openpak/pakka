package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"pakka/internal/officialevents"
	"pakka/internal/publisher"
	"pakka/internal/store"
)

func TestOfficialEventsHTTPEndpoints(t *testing.T) {
	acnhSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		dry, _ := body["dry_run"].(bool)
		evID, _ := body["event_id"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(officialevents.GiftDropOutcome{
			EventID:        evID,
			Channel:        "message_cards",
			DryRun:         dry,
			CandidateCount: 2,
			EligibleCount:  2,
			DeliveredCount: map[bool]int{true: 0, false: 2}[dry],
		})
	}))
	defer acnhSrv.Close()

	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	pub, err := publisher.New(publisher.Config{
		Store:    st,
		AdminKey: "admin-key-123",
		Categories: map[string]bool{
			publisher.CatLiveEvent: true,
		},
	}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	oe, err := officialevents.New(officialevents.Options{
		Adapters:  []officialevents.GiftDropAdapter{officialevents.NewACNHAdapter(acnhSrv.URL, "nx-key")},
		Publisher: pub,
		Store:     st,
	})
	if err != nil {
		t.Fatalf("officialevents: %v", err)
	}
	pub.SetOfficialEvents(oe)

	h := New(Options{
		Publisher:      pub,
		OfficialEvents: oe,
	}).Handler()

	// Auth required.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/official-events/status", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed status = %d, want 401", w.Code)
	}

	// Status OK.
	req := httptest.NewRequest(http.MethodGet, "/v1/official-events/status", nil)
	req.Header.Set("X-Admin-Key", "admin-key-123")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	// Propose -> queued draft, then approve via publisher queue -> delivered!
	planJSON := `{"game":"acnh","event_id":"official:acnh-gift:test-http","channel":"message_cards","header":"Hi","body":"Weekend gift!","footer":"Pakka","item_id":7211,"targets":[12345]}`
	req = httptest.NewRequest(http.MethodPost, "/v1/official-events/propose", bytes.NewBufferString(planJSON))
	req.Header.Set("X-Admin-Key", "admin-key-123")
	req.Header.Set("X-Actor", "tobagin")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("propose = %d: %s", w.Code, w.Body.String())
	}
	var prop struct {
		Mode    string `json:"mode"`
		DraftID string `json:"draft_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &prop)
	if prop.Mode != "queued" || prop.DraftID == "" {
		t.Fatalf("unexpected propose response: %+v", prop)
	}

	// Approve draft via existing /v1/publisher/drafts/{id}/approve endpoint!
	req = httptest.NewRequest(http.MethodPost, "/v1/publisher/drafts/"+prop.DraftID+"/approve", nil)
	req.Header.Set("X-Admin-Key", "admin-key-123")
	req.Header.Set("X-Actor", "tobagin")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("approve = %d: %s", w.Code, w.Body.String())
	}
	var approved publisher.Draft
	_ = json.Unmarshal(w.Body.Bytes(), &approved)
	if approved.Status != publisher.StatusPublished || approved.Result == nil || approved.Result.Refs["delivered"] != "2" {
		t.Fatalf("unexpected approved draft: %+v", approved)
	}
}
