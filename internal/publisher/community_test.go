package publisher

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNativeApproval(t *testing.T) {
	s, _, _ := newSvc(t, CatAnnounce)
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/community/announcements" || r.Header.Get("X-Publish-Key") != "dedicated" {
			t.Error("wrong route or key")
		}
		calls++
		w.Write([]byte(`{"key":"cup","revision":1}`))
	}))
	defer backend.Close()
	s.cfg.ChatURL = backend.URL
	s.cfg.ChatKey = "dedicated"
	s.Notify = func(string) { t.Error("native draft sent to Discord") }
	a := Action{Tool: ToolChat, Category: CatAnnounce, Title: "Race", Body: "Sunday", Bulletin: "cup", Revision: 1}
	if _, err := s.Submit(t.Context(), Staff("web:author"), a, true); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.Submit(t.Context(), Model(), a, false); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	out, err := s.Submit(t.Context(), Staff("web:author"), a, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(t.Context(), Staff("web:author"), out.DraftID); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("early delivery")
	}
	if _, err = s.Approve(t.Context(), Staff("web:reviewer"), out.DraftID); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}
