package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bwmarrin/discordgo"

	"pakka/internal/discord"
	"pakka/internal/tickets"
)

type stubTicketDiscord struct {
	created string
}

func (s *stubTicketDiscord) ForumTags(string) ([]discordgo.ForumTag, error)  { return nil, nil }
func (s *stubTicketDiscord) SetForumTags(string, []discordgo.ForumTag) error { return nil }
func (s *stubTicketDiscord) EditMessage(string, string, string, []discordgo.MessageComponent) error {
	return nil
}
func (s *stubTicketDiscord) SendMessage(string, string, []discordgo.MessageComponent, *tickets.Upload) (string, error) {
	return "m1", nil
}
func (s *stubTicketDiscord) EditThread(string, *[]string, *bool, *bool) error { return nil }
func (s *stubTicketDiscord) SendDM(string, string, []discordgo.MessageComponent, *tickets.Upload) error {
	return nil
}
func (s *stubTicketDiscord) ChannelParentID(string) string { return "" }
func (s *stubTicketDiscord) DownloadAttachment(context.Context, discord.AttachmentInfo) (*tickets.Upload, error) {
	return nil, nil
}
func (s *stubTicketDiscord) CreateForumPost(string, string, string, []string, []discordgo.MessageComponent) (string, string, error) {
	s.created = "thread-42"
	return "thread-42", "thread-42", nil
}

func TestCreateTicketEventAuthAndDispatch(t *testing.T) {
	stub := &stubTicketDiscord{}
	tb := discord.NewTicketBridge(discord.TicketBridgeOptions{
		Discord:      stub,
		ForumChannel: "forum-1",
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := New(Options{
		Tickets:          tb,
		TicketsIngestKey: "secret-ticket-key",
		Log:              slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h := srv.Handler()

	payload, _ := json.Marshal(tickets.Event{
		Type:   "opened",
		Source: "web",
		Ticket: tickets.Ticket{ID: 7, AccountID: "acct-1", Subject: "Help", Category: "switch", Status: "open"},
		Message: &tickets.Message{
			ID:   1,
			Body: "Hello from website",
		},
	})

	// Missing auth -> 401.
	req := httptest.NewRequest(http.MethodPost, "/v1/tickets/events", bytes.NewReader(payload))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth: want 401, got %d", rec.Code)
	}

	// Valid Bearer -> 200 and creates forum post.
	req = httptest.NewRequest(http.MethodPost, "/v1/tickets/events", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer secret-ticket-key")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid event: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if stub.created != "thread-42" {
		t.Fatalf("expected forum post created, got %q", stub.created)
	}
}
