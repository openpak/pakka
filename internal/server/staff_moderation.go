package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pakka/internal/discord"
	"pakka/internal/moderation"
)

// ModActor executes audited staff moderation actions against Discord and
// Pakka's moderation ledger. Satisfied by *discord.Bot.
type ModActor interface {
	ActModeration(id, action string, dur time.Duration, modID, reason string) (moderation.Case, string, error)
	ResolveRoomName(source, roomID string) string
}

type staffModCounts struct {
	Open      int `json:"open"`
	Banned    int `json:"banned"`
	Warned    int `json:"warned"`
	Silenced  int `json:"silenced"`
	Kicked    int `json:"kicked"`
	Dismissed int `json:"dismissed"`
	Reversed  int `json:"reversed"`
	Total     int `json:"total"`
}

func (s *Server) authorizeStaffBridge(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.ticketsIngestKey == "" || !keyEqual(r.Header.Get("Authorization"), "Bearer "+s.ticketsIngestKey) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func matchesModStatusFilter(c moderation.Case, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "open":
		return c.Status == moderation.StatusOpen
	case "actioned":
		return c.Status == moderation.StatusBanned ||
			c.Status == moderation.StatusWarned ||
			c.Status == moderation.StatusSilenced ||
			c.Status == moderation.StatusKicked
	case "closed":
		return c.Status == moderation.StatusDismissed || c.Status == moderation.StatusReversed
	default:
		return string(c.Status) == filter
	}
}

func (s *Server) listStaffModCases(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeStaffBridge(w, r) {
		return
	}
	if s.moderation == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "moderation unavailable"})
		return
	}
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 250 {
		limit = 250
	}

	all := s.moderation.List(false, 500)
	var counts staffModCounts
	counts.Total = len(all)
	out := make([]moderation.Case, 0, min(len(all), limit))
	for _, c := range all {
		switch c.Status {
		case moderation.StatusOpen:
			counts.Open++
		case moderation.StatusBanned:
			counts.Banned++
		case moderation.StatusWarned:
			counts.Warned++
		case moderation.StatusSilenced:
			counts.Silenced++
		case moderation.StatusKicked:
			counts.Kicked++
		case moderation.StatusDismissed:
			counts.Dismissed++
		case moderation.StatusReversed:
			counts.Reversed++
		}
		if !matchesModStatusFilter(c, status) || len(out) >= limit {
			continue
		}
		if c.RoomName == "" && s.modActor != nil {
			if name := s.modActor.ResolveRoomName(c.Source, c.RoomID); name != "" {
				c.RoomName = name
			}
		}
		out = append(out, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cases":  out,
		"counts": counts,
	})
}

type staffModActionRequest struct {
	Action   string `json:"action"`
	Duration string `json:"duration,omitempty"`
	Actor    string `json:"actor"`
	Reason   string `json:"reason,omitempty"`
}

func (s *Server) actStaffModCase(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeStaffBridge(w, r) {
		return
	}
	if s.moderation == nil || s.modActor == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "moderation actor unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid case id"})
		return
	}
	var req staffModActionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "dismiss", "warn", "silence", "kick", "ban", "reverse":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported moderation action"})
		return
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" || len(actor) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "actor is required"})
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > 1024 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reason too long"})
		return
	}
	var dur time.Duration
	if action == "silence" {
		dur = time.Hour
		if raw := strings.TrimSpace(req.Duration); raw != "" {
			parsed, ok := discord.ParseModDuration(raw)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid silence duration"})
				return
			}
			dur = parsed
		}
		if dur > 28*24*time.Hour {
			dur = 28 * 24 * time.Hour
		}
	}

	updated, msg, err := s.modActor.ActModeration(id, action, dur, actor, reason)
	if err != nil {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, moderation.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, moderation.ErrAlreadyResolved), errors.Is(err, discord.ErrModConflict):
			code = http.StatusConflict
		case errors.Is(err, discord.ErrModInvalid):
			code = http.StatusBadRequest
		case errors.Is(err, discord.ErrModUnavailable):
			code = http.StatusServiceUnavailable
		}
		errMsg := msg
		if errMsg == "" {
			errMsg = err.Error()
		}
		writeJSON(w, code, map[string]string{"error": errMsg})
		return
	}
	if updated.RoomName == "" {
		if name := s.modActor.ResolveRoomName(updated.Source, updated.RoomID); name != "" {
			updated.RoomName = name
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"case":    updated,
		"message": msg,
	})
}
