package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/liveevents"
	"pakka/internal/splatfest"
)

func TestCommunityCalendar(t *testing.T) {
	s := Server{modIngestKey: "secret"}
	w := httptest.NewRecorder()
	s.communityCalendar(w, httptest.NewRequest("GET", "/v1/community/calendar", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	now := time.Now().UTC()
	start, end := now.Add(time.Hour), now.Add(24*time.Hour)
	mid := start.Add(time.Hour)
	f := splatfest.FestStatus{ID: "fest", Title: "alpha vs bravo vs charlie", Start: &start, Mid: &mid, End: &end, Phase: "unavailable"}
	games := map[string]splatfest.GameSnapshot{"s3": {Fests: []splatfest.FestStatus{f, f, {ID: "bad", End: &end}}}}
	challenge := liveevents.EventSummary{ID: "jump", Title: "Jump", Start: &start, End: &end, Slots: []liveevents.ChallengeSlot{{Start: start, End: mid}, {Start: mid, End: end}, {Start: now, End: mid}}}
	kinds := map[string]liveevents.KindStatus{liveevents.KindS3Challenge: {Events: []liveevents.EventSummary{challenge}}, liveevents.KindArmsPartyCrash: {Configured: true, Label: "ARMS"}}
	feed := projectCalendar(now, games, kinds)
	if !feed.incomplete || len(feed.Events) != 3 || len(feed.Offline) != 1 {
		t.Fatal(feed)
	}
	for _, e := range feed.Events {
		if e.Game != "Splatoon 3" || strings.Contains(e.Title, "alpha") || e.Title == "Splatfest" && !strings.Contains(e.Detail, "Halftime") {
			t.Fatal(e)
		}
	}
	if len(projectCalendar(end, games, kinds).Events) != 0 {
		t.Fatal("expired events")
	}
}

func TestCalendarCancellation(t *testing.T) {
	now := time.Now()
	end := now.Add(time.Hour)
	f := splatfest.FestStatus{ID: "private-source-key", Start: &now, End: &end}
	feed := func() calendarFeed {
		return projectCalendar(now, map[string]splatfest.GameSnapshot{"s3": {Fests: []splatfest.FestStatus{f}}}, nil)
	}
	id := feed().Events[0].ID
	f.Phase = "cancelled"
	result := feed()
	if len(result.Events) != 0 || len(result.Cancelled) != 1 || result.Cancelled[0] != id || strings.Contains(id, f.ID) {
		t.Fatal(result)
	}
}

func TestCalendarChallengeOnlyShowsPlayableSlots(t *testing.T) {
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	firstEnd := start.Add(time.Hour)
	second := start.Add(8 * time.Hour)
	secondEnd := second.Add(time.Hour)
	challenge := liveevents.EventSummary{ID: "jump", Title: "Jump", Start: &start, End: &end}
	feed := func(at time.Time) []calendarEntry {
		return projectCalendar(at, nil, map[string]liveevents.KindStatus{liveevents.KindS3Challenge: {Events: []liveevents.EventSummary{challenge}}}).Events
	}
	if rows := feed(start); len(rows) != 0 {
		t.Fatal("unscheduled challenge", rows)
	}
	challenge.Slots = []liveevents.ChallengeSlot{{Start: start, End: firstEnd}, {Start: second, End: secondEnd}}
	if rows := feed(firstEnd); len(rows) != 1 || rows[0].Title != "Challenge · Jump" || !rows[0].Start.Equal(second) || !rows[0].End.Equal(secondEnd) {
		t.Fatal("gap between slots", rows)
	}
	if rows := feed(secondEnd); len(rows) != 0 {
		t.Fatal("after final slot", rows)
	}
}

func TestChallengeCalendarFromGameService(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const template = `{"challenges":[{"id":"jump","title":"High Jump!","phase":"upcoming","start":"2026-12-30T01:00:00Z","end":"2026-12-30T08:00:00Z","slots":[{"start":"2026-12-30T01:00:00Z","end":"2026-12-30T03:00:00Z"},{"start":"2026-12-30T06:00:00Z","end":"2026-12-30T08:00:00Z"}],%s"url":"https://ignored.invalid","event_type_id":"internal"}]}`
	for _, test := range []struct{ fields, want string }{
		{`"rule":1,"stages":[16,5],`, "Splat Zones · Wahoo World / Um’ami Ruins"},
		{`"rule":0,"stages":[7,15],`, "Turf War · Brinewater Springs / MakoMart"},
		{`"rule":5,"stages":[7,15],`, "Brinewater Springs / MakoMart"},
		{`"stages":[7,15],`, "Brinewater Springs / MakoMart"},
		{`"rule":2,"stages":[1,1],`, "Tower Control"},
		{`"rule":3,"stages":[1],`, "Rainmaker"},
		{`"rule":4,"stages":[-1,15],`, "Clam Blitz"},
		{"", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/events.json" {
				t.Error(r.URL.Path)
			}
			fmt.Fprintf(w, template, test.fields)
		}))
		kinds, err := liveevents.NewS3Client(srv.URL, "").Status(t.Context())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		rows := projectCalendar(now, nil, kinds).Events
		if len(rows) != 2 {
			t.Fatal(rows)
		}
		for _, row := range rows {
			expected := calendarKey(liveevents.KindS3Challenge, fmt.Sprintf("jump/%d", row.Start.Unix()))
			if row.Detail != test.want || row.ID != expected || row.Title != "Challenge · High Jump!" {
				t.Errorf("%s: %+v", test.fields, row)
			}
		}
	}
}

func TestCalendarGenericFestTitle(t *testing.T) {
	now := time.Now().UTC()
	end := now.Add(time.Hour)
	games := map[string]splatfest.GameSnapshot{"s3": {Fests: []splatfest.FestStatus{{ID: "3", Title: "Splatoon 3 Splatfest", Start: &now, End: &end}}}}
	if rows := projectCalendar(now, games, nil).Events; len(rows) != 1 || rows[0].Title != "Splatfest" {
		t.Fatal(rows)
	}
}
