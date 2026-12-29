// SPDX-License-Identifier: AGPL-3.0-only
package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFluxerCalendarPublicSources(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	start, end := now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Internal-Key") != "" || r.Header.Get("X-Publish-Key") != "" {
			t.Error("unexpected credential or method")
		}
		switch r.URL.RequestURI() {
		case "/api/v1/tournaments?official=true&limit=20":
			fmt.Fprintf(w, `{"items":[{"id":21,"official":true,"name":"Cup","community_code":"123412341234","team_scores":[5,7],"owner":"not-public","start":%q,"end":%q},{"id":22,"name":"not-public","start":%q,"end":%q}]}`, start, end, start, end)
		case "/api/v1/schedule.json":
			fmt.Fprintf(w, `{"game":"s3","vs":[{"start":%q,"end":%q,"modes":[{"kind":"regular","rule_name":"Turf_War","stages":[1,2]},{"kind":"not-public","stages":[3]}]}]}`, start, end)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("PAKKA_FLUXER_MK8_ORIGIN", srv.URL)
	t.Setenv("PAKKA_FLUXER_MK8D_ORIGIN", srv.URL+"/")
	t.Setenv("PAKKA_FLUXER_S3_ORIGIN", srv.URL)
	s := &Server{}
	feed := s.FluxerCalendar(t.Context())
	if feed.Incomplete || feed.Checked.Before(now) || len(feed.Events) != 3 {
		t.Fatal(feed)
	}
	raw, _ := json.Marshal(feed)
	if strings.Contains(string(raw), "not-public") {
		t.Fatal("unapproved fields")
	}
	for i, label := range []string{"Mario Kart 8 · Wii U", "Mario Kart 8 Deluxe · Switch"} {
		e := feed.Events[i]
		if e.ID != label+"/21" || e.Code != "123412341234" || e.Detail != "Team scores · 5 – 7" {
			t.Fatal(e)
		}
	}
	if e := feed.Events[2]; e.ID != fmt.Sprintf("s3/%d", now.Unix()) || !strings.Contains(e.Detail, "Turf War") {
		t.Fatal(e)
	}
	// A broken cup feed must not suppress the other games or cancel anything.
	t.Setenv("PAKKA_FLUXER_MK8D_ORIGIN", "https://user@invalid.invalid")
	feed = s.FluxerCalendar(t.Context())
	if !feed.Incomplete || len(feed.Events) != 2 || len(feed.Cancelled) != 0 {
		t.Fatal(feed)
	}
}

func TestFluxerCalendarRefusesRedirectAndExpiredSlots(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/tournaments":
			http.Redirect(w, r, "/other", 302)
		case "/api/v1/schedule.json":
			fmt.Fprint(w, `{"game":"s3","vs":[{"start":"2020-03-04T00:00:00Z","end":"2020-03-04T01:00:00Z","modes":[{"stages":[1,2]}]}]}`)
		default:
			t.Error("followed redirect")
		}
	}))
	defer srv.Close()
	if _, ok := publicGameEvents(t.Context(), srv.URL, "Mario Kart 8 · Wii U", time.Now()); ok {
		t.Fatal("accepted redirect")
	}
	if events, ok := publicGameEvents(t.Context(), srv.URL, "Splatoon 3", time.Now()); !ok || len(events) != 0 {
		t.Fatal(events)
	}
}
