package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDocsSearchVersionsAccentsAndPlayerPriority(t *testing.T) {
	index := map[string]any{
		"docs": []map[string]string{
			{
				"location": "contributors/backlog/",
				"title":    "Contributor Testing Backlog",
				"text":     "Switch firmware 22.5.0, 23.0.0, 23.0.1, 23.5.0 and Atmosphère 1.12.2 testing checklist.",
			},
			{
				"location": "players/setup/switch/",
				"title":    "Switch Setup",
				"text":     "Requires Atmosphère 1.12.2 and system firmware 22.5.0, 23.0.0, 23.0.1, 23.5.0 or 23.6.0. Error 2124-4007 means DNS misconfiguration.",
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(index)
	}))
	defer srv.Close()

	docs := NewDocs(srv.URL, "https://docs.openpak.org")

	// Dotted versions (23.6.0) stay intact and rank players/ guide first.
	raw := docs.Search(context.Background(), "23.6.0")
	if !strings.Contains(raw, "players/setup/switch/") || !strings.Contains(raw, "23.6.0") {
		t.Fatalf("expected 23.6.0 to match Switch Setup, got %s", raw)
	}

	// ASCII "atmosphere 1.12.2" matches accented "Atmosphère 1.12.2" and ranks players/ first.
	raw2 := docs.Search(context.Background(), "atmosphere 1.12.2")
	var parsed struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Excerpt string `json:"excerpt"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(raw2), &parsed); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, raw2)
	}
	if len(parsed.Results) < 2 || !strings.Contains(parsed.Results[0].URL, "players/setup/switch/") {
		t.Fatalf("expected players/setup/switch/ ranked #1 for atmosphere 1.12.2, got %+v", parsed.Results)
	}
	if !strings.Contains(parsed.Results[0].Excerpt, "Atmosphère 1.12.2") {
		t.Fatalf("expected accented excerpt preserved, got %q", parsed.Results[0].Excerpt)
	}

	// Hyphenated Switch error code stays intact.
	raw3 := docs.Search(context.Background(), "2124-4007")
	if !strings.Contains(raw3, "2124-4007") {
		t.Fatalf("expected 2124-4007 match, got %s", raw3)
	}
}
