package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/agy"
	"pakka/internal/discord"
)

type stubTriageModel struct{ reply string }

func (s stubTriageModel) Complete(context.Context, []agy.Message, []agy.Tool) (agy.Message, error) {
	return agy.Message{Role: agy.RoleAssistant, Content: s.reply}, nil
}

type stubTriageReplier struct {
	posts []struct{ ch, body string }
}

func (s *stubTriageReplier) Reply(string, string, string, string) (string, error) { return "m1", nil }
func (s *stubTriageReplier) EditReply(string, string, string) error               { return nil }
func (s *stubTriageReplier) DeleteReply(string, string) error                     { return nil }
func (s *stubTriageReplier) Typing(string) error                                  { return nil }
func (s *stubTriageReplier) PostStaff(ch, body string, _ []discordgo.MessageComponent) (string, error) {
	s.posts = append(s.posts, struct{ ch, body string }{ch, body})
	return "s1", nil
}
func (s *stubTriageReplier) UpdateStaff(string, string, string, []discordgo.MessageComponent) error {
	return nil
}

func TestT3CallbackEndpoints(t *testing.T) {
	rep := &stubTriageReplier{}
	tm := discord.NewTriageMonitor(discord.TriageOptions{
		Model:          stubTriageModel{reply: `{"verdict":"bug","valid":true,"staff_summary":"Crash on boot","analysis":"ok","suggested_reply":"hi"}`},
		TicketsEnabled: true,
		Replier:        rep,
	})
	tm.ProcessTicket(context.Background(), discord.TicketTriageInput{
		TicketID: 9, Subject: "Crash", Category: "bug", Body: "boom", ThreadID: "t-9",
	})
	// Extract generated report ID from posted card: "(`bug-xxxxxxxx`)"
	card := rep.posts[0].body
	start := bytes.Index([]byte(card), []byte("bug-"))
	if start < 0 || start+12 > len(card) {
		t.Fatalf("could not find report id in %q", card)
	}
	reportID := card[start : start+12]

	// Fail closed when callback key is empty.
	noKeySrv := New(Options{Triage: tm}).Handler()
	req := httptest.NewRequest(http.MethodPost, "/v1/triage/reports/"+reportID+"/thread", bytes.NewBufferString(`{"t3_thread_id":"thr-1"}`))
	req.Header.Set("Authorization", "Bearer anything")
	rr := httptest.NewRecorder()
	noKeySrv.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when key unset, got %d", rr.Code)
	}

	h := New(Options{Triage: tm, T3CallbackKey: "secret-key"}).Handler()

	// Bad URL scheme rejected.
	req = httptest.NewRequest(http.MethodPost, "/v1/triage/reports/"+reportID+"/thread", bytes.NewBufferString(`{"t3_thread_url":"javascript:alert(1)"}`))
	req.Header.Set("Authorization", "Bearer secret-key")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad url scheme, got %d", rr.Code)
	}

	// Record thread succeeds via X-Internal-Key with t3code:// scheme as well as t3-thread://.
	req = httptest.NewRequest(http.MethodPost, "/v1/triage/reports/"+reportID+"/thread", bytes.NewBufferString(`{"t3_thread_id":"thr-9","t3_thread_url":"t3code://threads/thr-9"}`))
	req.Header.Set("X-Internal-Key", "secret-key")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 recording t3code:// thread, got %d: %s", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/v1/triage/reports/"+reportID+"/thread", bytes.NewBufferString(`{"t3_thread_id":"thr-9","t3_thread_url":"t3-thread://v2/env/thr-9"}`))
	req.Header.Set("X-Internal-Key", "secret-key")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 recording thread, got %d: %s", rr.Code, rr.Body.String())
	}

	// Unknown report returns 404.
	req = httptest.NewRequest(http.MethodPost, "/v1/triage/reports/bug-00000000/followup", bytes.NewBufferString(`{"message":"hello"}`))
	req.Header.Set("Authorization", "Bearer secret-key")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown report, got %d", rr.Code)
	}

	// Follow-up posts to private ticket thread.
	before := len(rep.posts)
	req = httptest.NewRequest(http.MethodPost, "/v1/triage/reports/"+reportID+"/followup", bytes.NewBufferString(`{"message":"Please ask for error code."}`))
	req.Header.Set("Authorization", "Bearer secret-key")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || len(rep.posts) != before+1 || rep.posts[before].ch != "t-9" {
		t.Fatalf("expected 200 + post to t-9, got %d posts=%+v", rr.Code, rep.posts)
	}
}
