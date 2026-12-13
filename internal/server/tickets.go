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
	if s.tickets == nil {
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
