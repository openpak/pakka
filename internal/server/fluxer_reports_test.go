// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pakka/internal/config"
	"pakka/internal/discord"
	"pakka/internal/store"
)

func TestFluxerStaffReports(t *testing.T) {
	s := testServer(nil)
	feed, err := discord.NewStaffFeed(store.MustFiles(t.TempDir()), config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s.staffFeed = feed
	s.ticketsIngestKey = "bridge"
	s.reportSnapshot = filepath.Join(t.TempDir(), "reports")
	h := s.Handler()
	read := func(key string, code int) string {
		req := httptest.NewRequest("GET", "/v1/staff/reports", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	write := func(data string) {
		if err := os.WriteFile(s.reportSnapshot, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	snapshot := func(at time.Time, total int, items string) string {
		return fmt.Sprintf(`{"at":%q,"total":%d,"items":[%s]}`, at.Format(time.RFC3339Nano), total, items)
	}
	item := `{"receipt":"987654321123456789","reports":2,"queue":"urgent"}`
	good := snapshot(now, 1, item)
	if !strings.Contains(read("bridge", 503), "unavailable") {
		t.Fatal("missing snapshot treated as empty")
	}
	write(good)
	req := httptest.NewRequest("GET", "/v1/staff/activity", nil)
	req.Header.Set("Authorization", "Bearer bridge")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "987654321") {
		t.Fatal("reports leaked to unrelated staff")
	}
	if strings.Contains(read("other", 401), "987654321") {
		t.Fatal("leaked receipt")
	}
	for range 2 {
		var events []discord.StaffEvent
		if json.Unmarshal([]byte(read("bridge", 200)), &events) != nil || len(events) != 1 ||
			events[0].Stream != "moderation" || !strings.Contains(events[0].Message, "urgent") ||
			!strings.Contains(events[0].Message, "987654321123456789 · 2 pending") {
			t.Fatal("bad summary")
		}
	}
	if len(feed.Events()) != 0 {
		t.Fatal("snapshot persisted")
	}
	write(snapshot(now, 0, ""))
	if strings.Contains(read("bridge", 200), "Community") {
		t.Fatal("resolved incident retained")
	}
	for _, invalid := range []string{good + "{}", snapshot(now.Add(-3*time.Minute), 1, item),
		snapshot(now.Add(time.Minute), 1, item), snapshot(now, 2, item), strings.Repeat("x", 16385),
		strings.Replace(good, "urgent", "private", 1), strings.Replace(good, "987654321", "private", 1),
		strings.Replace(good, "2,", "0,", 1), strings.Replace(good, "{", `{"body":"private",`, 1)} {
		write(invalid)
		body := read("bridge", 503)
		if !strings.Contains(body, "unavailable") || strings.Contains(body, "private") || strings.Contains(body, "987654321") {
			t.Fatal("unsafe fallback")
		}
	}
	if fluxerReports("") != nil {
		t.Fatal("enabled by default")
	}
}

// Run only against the synthetic check-queue.sh fixture after adding a
// child_safety submission. No database connection is needed by Pakka.
func TestFluxerQueueExport(t *testing.T) {
	path := os.Getenv("PAKKA_TEST_QUEUE_FIXTURE")
	if path == "" {
		t.Skip("requires disposable PostgreSQL export")
	}
	events := fluxerReports(path)
	if len(events) != 7 || !strings.Contains(events[0].Message, "urgent") ||
		!strings.Contains(events[1].Message, "review") || !strings.Contains(events[6].Message, "standard") {
		t.Fatal("unexpected priorities or incident count")
	}
}
