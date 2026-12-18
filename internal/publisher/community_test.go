package publisher

import (
	"encoding/json"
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

func TestPublisherMentionsHook(t *testing.T) {
	s, ov, _ := newSvc(t, CatAnnounce)
	var seen []map[string]any
	mentionsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/community/mentions" || r.Header.Get("Authorization") != "Bearer web-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		seen = append(seen, payload)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer mentionsSrv.Close()

	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Key      string `json:"key"`
			Revision int    `json:"revision"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(req)
	}))
	defer chatSrv.Close()

	s.cfg.WebsiteURL = mentionsSrv.URL
	s.cfg.WebsiteKey = "web-key"
	s.cfg.ChatURL = chatSrv.URL
	s.cfg.ChatKey = "dedicated"

	// 1. OpenVerse post without @ still notifies website for live unread tracking.
	if _, err := s.Submit(t.Context(), Staff("admin"), Action{
		Tool:      ToolPost,
		Category:  CatAnnounce,
		Community: CommunityRef{ID: "123", Name: "English"},
		Body:      "Routine update without tags.",
	}, true); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0]["source"] != "" || seen[0]["community"] == "" || seen[0]["post"] == "" || seen[0]["body"] != "Routine update without tags." {
		t.Fatalf("unexpected OpenVerse notify payload without @: %+v", seen)
	}

	// 2. OpenVerse post with @mk8d @everyone triggers mentions hook with Bearer auth.
	_ = ov
	if _, err := s.Submit(t.Context(), Staff("admin"), Action{
		Tool:      ToolPost,
		Category:  CatAnnounce,
		Community: CommunityRef{ID: "123", Name: "English"},
		Body:      "@mk8d @everyone Weekend Cup opens soon!",
	}, true); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[1]["source"] != "" || seen[1]["community"] == "" || seen[1]["post"] == "" || seen[1]["body"] != "@mk8d @everyone Weekend Cup opens soon!" {
		t.Fatalf("unexpected OpenVerse mentions payload: %+v", seen)
	}

	// 3. Native #updates announcement without @ still notifies website.
	draftPlain, err := s.Submit(t.Context(), Staff("web:author"), Action{
		Tool:     ToolChat,
		Category: CatAnnounce,
		Title:    "Patch Notes",
		Body:     "Routine maintenance complete.",
		Bulletin: "patch-notes",
		Revision: 1,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(t.Context(), Staff("web:reviewer"), draftPlain.DraftID); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[2]["source"] != "announcement" || seen[2]["post"] != "announcement:patch-notes:1" {
		t.Fatalf("unexpected plain announcement notify payload: %+v", seen)
	}

	// 4. Native #updates announcement with @ triggers source="announcement".
	draft, err := s.Submit(t.Context(), Staff("web:author"), Action{
		Tool:     ToolChat,
		Category: CatAnnounce,
		Title:    "Cup Live",
		Body:     "@ssbu check brackets",
		Bulletin: "cup-news",
		Revision: 2,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(t.Context(), Staff("web:reviewer"), draft.DraftID); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 4 || seen[3]["source"] != "announcement" || seen[3]["post"] != "announcement:cup-news:2" {
		t.Fatalf("unexpected announcement mentions payload: %+v", seen)
	}
}
