package server

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"pakka/internal/agy"
	"pakka/internal/publisher"
	"pakka/internal/store"
	"strings"
	"testing"
)

type adviceModel struct{ calls int }

func (m *adviceModel) Complete(_ context.Context, _ []agy.Message, tools []agy.Tool) (agy.Message, error) {
	if len(tools) > 0 {
		panic("unexpected staff tools")
	}
	m.calls++
	return agy.Message{Content: "private"}, nil
}
func TestStaffAdvice(t *testing.T) {
	pub, err := publisher.New(publisher.Config{Categories: map[string]bool{publisher.CatTournament: true}, OpenVerseURL: "x", OpenVerseKey: "k", AdminKey: "k", Store: store.MustFiles(t.TempDir())}, &memOV{posts: map[string]publisher.PostRequest{}}, nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := testServer(nil)
	srv.publisher = pub
	m := &adviceModel{}
	srv.exceptional = m
	h := srv.Handler()
	for _, tc := range []struct {
		key, actor, confirm string
		want                int
	}{{"", "staff", "true", 401}, {"k", "", "true", 403}, {"k", "staff", "false", 403}, {"k", "staff", "true", 200}} {
		r := httptest.NewRequest("POST", "/v1/publisher/advice", strings.NewReader(`{"kind":"investigation","text":"facts","confirm":`+tc.confirm+`}`))
		r.Header.Set("X-Admin-Key", tc.key)
		r.Header.Set("X-Approver", tc.actor)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if m.calls != 1 {
		t.Fatal(m.calls)
	}
}
