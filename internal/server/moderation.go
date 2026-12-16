package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"pakka/internal/moderation"
)

// createModerationMessage ingests a chat message from an external OpenPak
// chat service (e.g. openpak/chat, OpenVerse, game chat relays) into Pakka's
// async conversation moderation monitor. Localhost/private-network only; when
// ModIngestKey is set, Authorization: Bearer <key> or X-Internal-Key must match.
func (s *Server) createModerationMessage(w http.ResponseWriter, r *http.Request) {
	if s.moderation == nil {
		writeError(w, http.StatusServiceUnavailable, "moderation monitor disabled")
		return
	}
	if s.modIngestKey != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got == "" {
			got = r.Header.Get("X-Internal-Key")
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.modIngestKey)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
	}
	var msg moderation.Message
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&msg); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	msg.Source = strings.TrimSpace(msg.Source)
	if strings.EqualFold(msg.Source, "discord") {
		writeError(w, http.StatusBadRequest, "discord is reserved for gateway messages")
		return
	}
	msg.RoomID = strings.TrimSpace(msg.RoomID)
	msg.AuthorID = strings.TrimSpace(msg.AuthorID)
	msg.Content = strings.TrimSpace(msg.Content)
	if msg.Source == "" || msg.RoomID == "" || msg.AuthorID == "" || (msg.Content == "" && len(msg.Attachments) == 0) {
		writeError(w, http.StatusBadRequest, "source, room_id, author_id, and content are required")
		return
	}
	queued := s.moderation.Submit(msg)
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": queued})
}

// Native assessments have a mandatory key and no Discord side effects.
func (s *Server) assessCommunity(w http.ResponseWriter, r *http.Request) {
	if s.modIngestKey == "" || subtle.ConstantTimeCompare([]byte(s.modIngestKey), []byte(r.Header.Get("X-Internal-Key"))) != 1 {
		writeError(w, 401, "unauthorized")
		return
	}
	var req struct {
		moderation.Message
		Recent []moderation.Message `json:"recent,omitempty"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&req) != nil {
		writeError(w, 400, "invalid message")
		return
	}
	req.Message.Content = strings.TrimSpace(req.Message.Content)
	if req.RoomID == "" || req.MessageID == "" || req.AuthorID == "" || (req.Content == "" && len(req.Attachments) == 0) {
		writeError(w, 400, "invalid message")
		return
	}
	result, err := s.moderation.AssessCommunityWithContext(r.Context(), req.Message, req.Recent)
	if err != nil {
		writeError(w, 503, "assessment unavailable")
		return
	}
	writeJSON(w, 200, result)
}
