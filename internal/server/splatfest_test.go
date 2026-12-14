package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

func TestSplatfestAdminEndpoints(t *testing.T) {
	var published int
	rot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/festival/current":
			_, _ = w.Write([]byte(`{"current":null}`))
		case "/internal/v1/festival/dry-run":
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":true,"id":2101,"bytes":512,"sha256":"deadbeef"}`))
		case "/internal/v1/festival/publish":
			published++
			_, _ = w.Write([]byte(`{"ok":true,"dry_run":false,"id":2101,"data_ids":{"app1":"42"}}`))
		}
	}))
	defer rot.Close()

	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/fests.json":
			_, _ = w.Write([]byte(`{"game":"s3","fests":[]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/internal/v1/fests/JUEA-00201":
			_, _ = w.Write([]byte(`{"deleted":true}`))
		}
	}))
	defer s3.Close()

	st := store.MustFiles(t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ov := &memOV{posts: map[string]publisher.PostRequest{}}
	pub, err := publisher.New(publisher.Config{
		Categories:   map[string]bool{publisher.CatSplatfest: true},
		OpenVerseURL: "x", OpenVerseKey: "k", AdminKey: "k", Store: st,
	}, ov, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	sf, err := splatfest.New(splatfest.Options{
		S1:        splatfest.NewS1Client("", "", rot.URL, "rk"),
		S3:        splatfest.NewS3Client(s3.URL, "sk"),
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	pub.SetSplatfest(sf)

	srv := testServer(nil)
	srv.publisher = pub
	srv.splatfest = sf
	h := srv.Handler()

	// Unauthenticated rejected.
	if rec := call(h, "GET", "/v1/splatfest/status", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status: %d", rec.Code)
	}

	// Status works.
	if rec := call(h, "GET", "/v1/splatfest/status?game=s3", "k", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"s3"`) {
		t.Fatalf("status: %d %s", rec.Code, rec.Body.String())
	}

	plan := `{"game":"s1","id":"2101","teams":["Dawn","Dusk"],"stages":[1,7,8],"announce":"2030-01-01T10:00:00Z","start":"2030-01-05T10:00:00Z","end":"2030-01-06T10:00:00Z","result":"2030-01-06T11:00:00Z"}`

	// Dry-run succeeds without queuing or publishing.
	if rec := call(h, "POST", "/v1/splatfest/dry-run", "k", plan); rec.Code != http.StatusOK || published != 0 {
		t.Fatalf("dry-run: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}

	// Propose queues a draft (202), does NOT publish yet.
	rec := call(h, "POST", "/v1/splatfest/propose", "k", plan)
	if rec.Code != http.StatusAccepted || published != 0 {
		t.Fatalf("propose: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}
	var out struct {
		Mode    string `json:"mode"`
		DraftID string `json:"draft_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Mode != "queued" || out.DraftID == "" {
		t.Fatalf("unexpected propose out: %+v", out)
	}

	// Approving the draft publishes once!
	if rec := call(h, "POST", "/v1/publisher/drafts/"+out.DraftID+"/approve", "k", ""); rec.Code != http.StatusOK || published != 1 {
		t.Fatalf("approve: %d %s published=%d", rec.Code, rec.Body.String(), published)
	}

	// Poll baselines silently.
	if rec := call(h, "POST", "/v1/splatfest/poll", "k", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"baselined":true`) {
		t.Fatalf("poll: %d %s", rec.Code, rec.Body.String())
	}

	// Cancel S3 fest works.
	if rec := call(h, "DELETE", "/v1/splatfest/s3/JUEA-00201", "k", ""); rec.Code != http.StatusOK {
		t.Fatalf("cancel s3: %d %s", rec.Code, rec.Body.String())
	}

	_ = time.Second
}
