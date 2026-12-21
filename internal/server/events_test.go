package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pakka/internal/liveevents"
	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

func TestEventsAdminEndpoints(t *testing.T) {
	published := 0
	cancelled := ""
	grants := 0

	mk8d := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tournaments":
			_, _ = w.Write([]byte(`{"items":[{"id":9001,"name":"Weekend Cup","community_code":"1111-2222-3333","participants":4,"season":2}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/tournaments/validate":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPut && r.URL.Path == "/internal/v1/tournaments":
			published++
			_, _ = w.Write([]byte(`{"ok":true,"tournament":{"id":9002,"name":"Spring Cup"}}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/internal/v1/tournaments/"):
			cancelled = strings.TrimPrefix(r.URL.Path, "/internal/v1/tournaments/")
			_, _ = w.Write([]byte(`{"deleted":true}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/participants"):
			_, _ = w.Write([]byte(`{"game":"mk8d","namespace":"switch","event_id":9001,"participants":[{"subject":"0001","score":100,"team":0}]}`))
		}
	}))
	defer mk8d.Close()

	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grants++
		_, _ = w.Write([]byte(`{"results":[{"status":"granted"}],"unknown":[]}`))
	}))
	defer rw.Close()

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ov := &memOV{posts: map[string]publisher.PostRequest{}}
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatTournament: true, publisher.CatLiveEvent: true},
		OpenVerseURL: "x", OpenVerseKey: "k", AdminKey: "k", Store: st,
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

	srv := testServer(nil)
	srv.publisher = pub
	srv.events = le
	h := srv.Handler()

	// Unauthenticated requests are rejected.
	if rec := call(h, "GET", "/v1/events/status", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status: %d", rec.Code)
	}

	// Status returns 200.
	if rec := call(h, "GET", "/v1/events/status?kind=mk8d_cup", "k", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Weekend Cup"`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}

	plan := `{"kind":"mk8d_cup","id":"9002","title":"Spring Cup","payload":{"name":"Spring Cup"}}`

	check := call(h, "POST", "/v1/events/preflight", "k", `{"start":"2030-01-01T10:00:00Z","end":"2030-01-01T11:00:00Z","reward":{"kind":"mk8d_cup","event_id":"9001","item_id":"badge","reason":"Cup"}}`)
	if check.Code != 200 || !strings.Contains(check.Body.String(), `"artwork":"missing"`) || !strings.Contains(check.Body.String(), `"eligibility":1`) || grants != 0 || published != 0 {
		t.Fatal(check.Code, check.Body.String())
	}
	// Dry-run validates without mutating.
	if rec := call(h, "POST", "/v1/events/dry-run", "k", plan); rec.Code != http.StatusOK || published != 0 {
		t.Fatalf("dry-run: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}

	// Propose queues a draft without publishing immediately.
	rec := call(h, "POST", "/v1/events/propose", "k", plan)
	if rec.Code != http.StatusAccepted || published != 0 {
		t.Fatalf("propose: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}
	var prop struct {
		Mode    string `json:"mode"`
		DraftID string `json:"draft_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &prop)
	if prop.Mode != "queued" || prop.DraftID == "" {
		t.Fatalf("unexpected propose out: %+v", prop)
	}

	// Approving the draft publishes to MK8D.
	if rec := call(h, "POST", "/v1/publisher/drafts/"+prop.DraftID+"/approve", "k", `{}`); rec.Code != http.StatusOK || published != 1 {
		t.Fatalf("approve: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}

	// Reward preview and propose workflow.
	rPlan := `{"kind":"mk8d_cup","event_id":"9001","item_id":"badge-mk8d","reason":"Weekend Cup"}`
	if rec := call(h, "POST", "/v1/events/reward/preview", "k", rPlan); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"eligible_count":1`) {
		t.Fatalf("reward preview: %d %s", rec.Code, rec.Body.String())
	}
	rec = call(h, "POST", "/v1/events/reward/propose", "k", rPlan)
	if rec.Code != http.StatusAccepted || grants != 0 {
		t.Fatalf("reward propose: %d %s grants=%d", rec.Code, rec.Body.String(), grants)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &prop)
	if rec := call(h, "POST", "/v1/publisher/drafts/"+prop.DraftID+"/approve", "k", `{}`); rec.Code != http.StatusOK || grants != 1 {
		t.Fatalf("reward approve: %d %s grants=%d", rec.Code, rec.Body.String(), grants)
	}

	// Poll and cancel endpoints.
	if rec := call(h, "POST", "/v1/events/poll", "k", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("poll: %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(h, "DELETE", "/v1/events/mk8d_cup/9002", "k", ""); rec.Code != http.StatusOK || cancelled != "9002" {
		t.Fatalf("cancel: %d %s cancelled=%q", rec.Code, rec.Body.String(), cancelled)
	}
}
