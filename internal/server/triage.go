package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"pakka/internal/discord"
)

func (s *Server) authorizeT3Callback(r *http.Request) bool {
	if s.t3CallbackKey == "" {
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" || got == r.Header.Get("Authorization") {
		got = r.Header.Get("X-Internal-Key")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.t3CallbackKey)) == 1
}

// recordTriageT3Thread records T3 Code's async thread ID and link on a stored
// triage bug report so subsequent follow-ups route to the same thread.
func (s *Server) recordTriageT3Thread(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeT3Callback(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.triage == nil {
		writeError(w, http.StatusServiceUnavailable, "triage disabled")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "report id is required")
		return
	}
	var req struct {
		ThreadID   string `json:"t3_thread_id"`
		ThreadURL  string `json:"t3_thread_url"`
		DeliveryID string `json:"t3_delivery_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	req.ThreadURL = strings.TrimSpace(req.ThreadURL)
	req.DeliveryID = strings.TrimSpace(req.DeliveryID)
	if req.ThreadID == "" && req.ThreadURL == "" && req.DeliveryID == "" {
		writeError(w, http.StatusBadRequest, "t3_thread_id, t3_thread_url, or t3_delivery_id is required")
		return
	}
	if req.ThreadURL != "" && !strings.HasPrefix(req.ThreadURL, "t3code://") && !strings.HasPrefix(req.ThreadURL, "t3-thread://") && !strings.HasPrefix(req.ThreadURL, "https://") {
		writeError(w, http.StatusBadRequest, "t3_thread_url must use t3code://, t3-thread://, or https://")
		return
	}
	if len(req.ThreadID) > 256 || len(req.ThreadURL) > 512 || len(req.DeliveryID) > 256 {
		writeError(w, http.StatusBadRequest, "field too long")
		return
	}
	rep, ok := s.triage.RecordT3Thread(id, req.ThreadID, req.ThreadURL, req.DeliveryID)
	if !ok {
		writeError(w, http.StatusNotFound, "report not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"report_id":      rep.ID,
		"t3_thread_id":   rep.T3ThreadID,
		"t3_thread_url":  rep.T3ThreadURL,
		"t3_delivery_id": rep.T3DeliveryID,
	})
}

// postTriageT3Followup posts a curated, staff-only update or clarifying question
// from a T3 investigation thread to the ticket's private #tickets forum thread
// (or the report's staff #alerts channel). It never messages players directly.
func (s *Server) postTriageT3Followup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorizeT3Callback(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.triage == nil {
		writeError(w, http.StatusServiceUnavailable, "triage disabled")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "report id is required")
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if req.Message == "" || len(req.Message) > 1800 {
		writeError(w, http.StatusBadRequest, "message must be 1..1800 characters")
		return
	}
	rep, err := s.triage.PostT3Followup(id, req.Message)
	if err != nil {
		if errors.Is(err, discord.ErrTriageReportNotFound) {
			writeError(w, http.StatusNotFound, "report not found")
			return
		}
		s.log.Warn("triage T3 follow-up post failed", "report_id", id, "err", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"report_id": rep.ID,
	})
}
