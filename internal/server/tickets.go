package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"pakka/internal/tickets"
)

// createTicketEvent receives ticket lifecycle events from website (/help, app,
// /admin/tickets) and mirrors them into the staff #tickets Discord Forum channel.
// Secured by TicketsIngestKey (Authorization: Bearer <key> or X-Internal-Key).
func (s *Server) createTicketEvent(w http.ResponseWriter, r *http.Request) {
	if s.tickets == nil && s.ticketResolver == nil {
		writeError(w, http.StatusServiceUnavailable, "tickets bridge disabled")
		return
	}
	if s.ticketsIngestKey != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got == "" {
			got = r.Header.Get("X-Internal-Key")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.ticketsIngestKey)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}
	var ev tickets.Event
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&ev); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ev.Type = strings.TrimSpace(ev.Type)
	if ev.Type == "" || ev.Ticket.ID <= 0 {
		writeError(w, http.StatusBadRequest, "type and ticket.id are required")
		return
	}
	if s.ticketResolver != nil && s.ticketsIngestKey != "" {
		resolved, err := s.ticketResolver.ResolveOpening(r.Context(), ev)
		if err != nil {
			s.log.Warn("automatic ticket reply unavailable", "ticket", ev.Ticket.ID)
		}
		if resolved {
			writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
			return
		}
	}
	if s.tickets == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "manual"})
		return
	}
	threadID, err := s.tickets.HandleWebsiteEvent(r.Context(), ev)
	if err != nil {
		s.log.Warn("ticket event handling failed", "type", ev.Type, "ticket", ev.Ticket.ID, "err", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "ok",
		"discord_thread_id": threadID,
	})
}

func (s *Server) assistTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.ticketsIngestKey == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.ticketsIngestKey)) != 1 {
		writeError(w, 401, "unauthorized")
		return
	}
	var cmd struct {
		ID                  int64
		Actor, Action, Note string
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&cmd) != nil || cmd.ID < 1 || cmd.Actor == "" || len(cmd.Note) > 1500 || (cmd.Action != "draft" && cmd.Action != "t3" && cmd.Action != "t3_status") {
		writeError(w, 400, "invalid request")
		return
	}
	result, ok := s.tickets.AssistTicketDetail(r.Context(), cmd.ID, cmd.Actor, cmd.Action, cmd.Note)
	if !ok {
		writeError(w, 502, "ticket assistance unavailable")
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) suggestTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.ticketsIngestKey == "" || !keyEqual(r.Header.Get("Authorization"), "Bearer "+s.ticketsIngestKey) {
		writeError(w, 401, "unauthorized")
		return
	}
	if s.ticketResolver == nil {
		writeError(w, 503, "unavailable")
		return
	}
	var input struct{ Subject, Category, Message string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&input) != nil || len(input.Subject) > 200 || len(input.Message) > 20000 {
		writeError(w, 400, "invalid question")
		return
	}
	answer, guide := s.ticketResolver.Suggest(input.Subject, input.Category, input.Message)
	writeJSON(w, 200, map[string]string{"answer": answer, "guide": guide})
}
