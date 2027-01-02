package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"pakka/internal/agy"
	"pakka/internal/discord"
)

func TestStaffThreadBridge(t *testing.T) {
	s := testServer(nil)
	s.ticketsIngestKey = "fixture"
	s.triage = &discord.TriageMonitor{}
	s.channelModel = &stubModel{replies: []agy.Message{{Content: "First reply"}, {Content: "Second reply"}}}
	call := func(auth, actor, action, id string, code int) discord.StaffThread {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"Access": map[string]string{"Actor": actor}, "Action": action, "ID": id, "Question": "test question"})
		r := httptest.NewRequest("POST", "/v1/staff/threads", strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != code || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal(w.Code, w.Body.String())
		}
		if code != 200 {
			return discord.StaffThread{}
		}
		var data struct{ Threads []discord.StaffThread }
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || len(data.Threads) != 1 {
			t.Fatal(w.Body.String())
		}
		return data.Threads[0]
	}
	call("bad", "me", "list", "", 401)
	row := call("fixture", "me", "ask", "", 200)
	if len(row.Messages) != 2 || row.ID == "" {
		t.Fatal(row)
	}
	if len(call("fixture", "me", "list", "", 200).Messages) != 0 {
		t.Fatal("list leaked text")
	}
	call("fixture", "other", "view", row.ID, 404)
	call("fixture", "other", "ask", row.ID, 404)
	if len(call("fixture", "me", "ask", row.ID, 200).Messages) != 4 {
		t.Fatal("lost turns")
	}
	call("fixture", "me", "investigate", "activity-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 403)
}
