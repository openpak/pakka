package server

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"pakka/internal/agy"
	"pakka/internal/discord"
)

var activityThreadID = regexp.MustCompile("^activity-[a-f0-9]{32}$")

func (s *Server) staffThreads(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if s.ticketsIngestKey == "" || !keyEqual(r.Header.Get("Authorization"), "Bearer "+s.ticketsIngestKey) {
		writeError(w, 401, "unauthorized")
		return
	}
	if s.triage == nil {
		writeError(w, 503, "staff history unavailable")
		return
	}
	var cmd struct {
		Action, ID, Subject, Summary, Question string
		AdminOnly                              bool
		Access                                 discord.StaffAccess
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&cmd) != nil || cmd.Access.Actor == "" || len(cmd.ID) > 128 {
		writeError(w, 400, "invalid request")
		return
	}
	switch cmd.Action {
	case "investigate":
		if !cmd.Access.Services || cmd.AdminOnly && !cmd.Access.Admin || !activityThreadID.MatchString(cmd.ID) || cmd.Subject == "" || cmd.Summary == "" {
			writeError(w, 403, "invalid investigation")
			return
		}
		if err := s.triage.OpenActivity(r.Context(), cmd.ID, cmd.Subject, cmd.Summary, cmd.Access.Actor, cmd.AdminOnly); err != nil {
			writeError(w, 502, "investigation unavailable")
			return
		}
	case "ask":
		if len(cmd.Question) > 2000 || strings.TrimSpace(cmd.Question) == "" {
			writeError(w, 400, "question required")
			return
		}
		messages := []agy.Message{{Role: agy.RoleSystem, Content: "You are Pakka, an internal OpenPak Staff assistant. Help staff review and troubleshoot issues. Give concise advice. No tools are available. Do not claim to have performed actions or accessed systems. Never include secrets or personal data."}}
		if cmd.ID != "" {
			rows, err := s.triage.StaffThreads(cmd.Access, cmd.ID)
			if err != nil || len(rows) != 1 || rows[0].Source != "pakka" {
				writeError(w, 404, "conversation unavailable")
				return
			}
			turns := rows[0].Messages
			for _, turn := range turns[max(0, len(turns)-12):] {
				role := agy.RoleUser
				if turn.From == "Pakka" {
					role = agy.RoleAssistant
				}
				messages = append(messages, agy.Message{Role: role, Content: turn.Text})
			}
		}
		if s.channelModel == nil || !s.acquire(r) {
			writeError(w, 503, "Pakka unavailable")
			return
		}
		defer s.release()
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		question := discord.StaffText(cmd.Question)
		reply, err := s.channelModel.Complete(ctx, append(messages, agy.Message{Role: agy.RoleUser, Content: question}), nil)
		if err != nil || len(reply.ToolCalls) != 0 || strings.TrimSpace(reply.Content) == "" {
			writeError(w, 502, "Pakka unavailable")
			return
		}
		cmd.ID, err = s.triage.RecordQuestion(cmd.Access.Actor, cmd.ID, question, reply.Content)
		if err != nil {
			writeError(w, 503, "history unavailable")
			return
		}
	case "list":
		cmd.ID = ""
	case "view":
		if cmd.ID == "" {
			writeError(w, 400, "thread required")
			return
		}
	default:
		writeError(w, 400, "unknown action")
		return
	}
	rows, err := s.triage.StaffThreads(cmd.Access, cmd.ID)
	if err != nil {
		writeError(w, 503, "history unavailable")
		return
	}
	if cmd.ID != "" && len(rows) == 0 {
		writeError(w, 404, "thread unavailable")
		return
	}
	writeJSON(w, 200, map[string]any{"threads": rows})
}
