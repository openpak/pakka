// SPDX-License-Identifier: AGPL-3.0-only
package fairplay

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/store"
)

func testService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	t.Setenv("FAIRPLAY_WEB_KEY", strings.Repeat("w", 32))
	t.Setenv("FAIRPLAY_INGEST_KEY", strings.Repeat("i", 32))
	t.Setenv("FAIRPLAY_MODE", "monitor")
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	return s, st
}
func TestMonitoringAndEnforcement(t *testing.T) {
	s, st := testService(t)
	q := Request{Op: "check", Title: "mario-kart-8-deluxe", Account: "a", Board: "0", Kind: "score", Value: 0}
	for range 2 {
		out, code := s.handle(q)
		if !out.Flag || out.Hold || out.Restricted || code != 200 {
			t.Fatal(out, code)
		}
	}
	s, err := New(st)
	if err != nil || len(s.state.Cases) != 1 || s.state.Cases[0].Count != 2 {
		t.Fatal(err, s.state)
	}
	review := Request{Op: "review", Action: "disqualify", ID: s.state.Cases[0].ID, Actor: "staff", Reason: "reviewed"}
	if _, code := s.handle(review); code != 409 {
		t.Fatal(code)
	}
	s.enforce = true
	if o, _ := s.handle(q); !o.Hold || o.Restricted {
		t.Fatal(o)
	}
	q.Value = 91000
	if o, _ := s.handle(q); o.Hold {
		t.Fatal(o)
	}
	if _, code := s.handle(review); code != 200 {
		t.Fatal(code)
	}
	if o, _ := s.handle(Request{Op: "excluded"}); len(o.Cases) != 1 {
		t.Fatal(o)
	}
	if o, _ := s.handle(Request{Op: "check", Account: "a", Kind: "reward", Title: "other"}); !o.Hold {
		t.Fatal(o)
	}
	q.Kind = "rating"
	q.Board = "rating"
	q.Value = 200
	s.handle(q)
	q.Value = 1200
	if o, _ := s.handle(q); !o.Flag {
		t.Fatal("rating jump missed")
	}
}
func TestReportAppealAndExpiry(t *testing.T) {
	s, _ := testService(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	match := Request{Op: "match", Session: "sensitive-room-id", Title: "game", Players: []Player{{"a", "Alice"}, {"b", "Bob"}}}
	s.handle(match)
	s.handle(match)
	mine, _ := s.handle(Request{Op: "mine", Actor: "a"})
	if len(mine.Peers) != 1 || mine.Peers[0].Name != "Bob" || strings.Contains(mine.Peers[0].ID, match.Session) {
		t.Fatal(mine)
	}
	report := Request{Op: "report", ID: mine.Peers[0].ID, Reason: "observed", Actor: "outsider"}
	if _, code := s.handle(report); code == 200 {
		t.Fatal("outsider")
	}
	report.Actor = "a"
	if _, code := s.handle(report); code != 200 {
		t.Fatal(code)
	}
	if _, code := s.handle(report); code != 409 {
		t.Fatal("duplicate")
	}
	s.enforce = true
	review := Request{Op: "review", Actor: "mod", ID: s.state.Cases[0].ID, Action: "restrict", Reason: "confirmed"}
	if _, code := s.handle(review); code != 200 {
		t.Fatal(code)
	}
	if o, _ := s.handle(Request{Op: "check", Account: "b", Kind: "matchmaking", Title: "another"}); !o.Restricted {
		t.Fatal(o)
	}
	appeal := Request{Op: "appeal", ID: review.ID, Actor: "a", Reason: "please review"}
	if _, code := s.handle(appeal); code != 403 {
		t.Fatal(code)
	}
	appeal.Actor = "b"
	if _, code := s.handle(appeal); code != 200 {
		t.Fatal(code)
	}
	if _, code := s.handle(appeal); code != 403 {
		t.Fatal("duplicate appeal")
	}
	view, _ := s.handle(Request{Op: "mine", Actor: "b"})
	if len(view.Cases) != 1 || view.Cases[0].Reporter != "" || view.Cases[0].Evidence != "" {
		t.Fatal(view)
	}
	review.Action = "uphold"
	s.handle(review)
	now = now.Add(25 * time.Hour)
	if o, _ := s.handle(Request{Op: "check", Account: "b"}); o.Restricted {
		t.Fatal("restriction persisted")
	}
	now = now.Add(7 * 24 * time.Hour)
	if o, _ := s.handle(Request{Op: "mine", Actor: "a"}); len(o.Peers) > 0 {
		t.Fatal("expired roster")
	}
}
func TestKeySeparation(t *testing.T) {
	s, _ := testService(t)
	for _, tc := range []struct {
		key, op string
		want    int
	}{{s.ingest, "queue", 401}, {s.web, "queue", 200}, {s.web, "check", 401}, {"", "mine", 401}, {s.ingest, "check", 200}} {
		b, _ := json.Marshal(Request{Account: "a", Op: tc.op})
		r := httptest.NewRequest("POST", "/", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(tc.op, w.Code)
		}
	}
}

func TestErase(t *testing.T) {
	s, st := testService(t)
	s.handle(Request{Op: "match", Session: "room", Title: "kart", Players: []Player{{"a", "Alice"}, {"b", "Bob"}}})
	for _, who := range []string{"a", "b"} {
		s.handle(Request{Op: "check", Kind: "ghost", Account: who, Reason: "review"})
	}
	if err := s.Erase("a"); err != nil {
		t.Fatal(err)
	}
	s, err := New(st)
	if err != nil || len(s.state.Matches) != 0 || len(s.state.Cases) != 1 || s.state.Cases[0].Account != "b" {
		t.Fatal(err, s.state)
	}
}
