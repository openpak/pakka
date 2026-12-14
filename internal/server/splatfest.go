package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"pakka/internal/publisher"
)

func (s *Server) registerSplatfest(mux *http.ServeMux) {
	if s.publisher == nil {
		return
	}
	h := func(f http.HandlerFunc) http.HandlerFunc { return s.pubAuth(f) }
	mux.HandleFunc("GET /v1/splatfest/status", h(s.sfStatus))
	mux.HandleFunc("POST /v1/splatfest/dry-run", h(s.sfDryRun))
	mux.HandleFunc("POST /v1/splatfest/propose", h(s.sfPropose))
	mux.HandleFunc("POST /v1/splatfest/reward/preview", h(s.sfRewardPreview))
	mux.HandleFunc("POST /v1/splatfest/reward/propose", h(s.sfRewardPropose))
	mux.HandleFunc("POST /v1/splatfest/poll", h(s.sfPoll))
	mux.HandleFunc("DELETE /v1/splatfest/s3/{id}", h(s.sfCancelS3))
}

func decodeSplatfestRewardPlan(w http.ResponseWriter, r *http.Request) (publisher.SplatfestRewardPlan, bool) {
	var plan publisher.SplatfestRewardPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return plan, false
	}
	return plan, true
}

func (s *Server) sfCheck(w http.ResponseWriter) bool {
	if s.splatfest == nil {
		writeError(w, http.StatusServiceUnavailable, "splatfest service is not configured")
		return false
	}
	return true
}

func decodeSplatfestPlan(w http.ResponseWriter, r *http.Request) (publisher.SplatfestPlan, bool) {
	var plan publisher.SplatfestPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return plan, false
	}
	return plan, true
}

func sfErrorStatus(err error) int {
	switch {
	case errors.Is(err, publisher.ErrBadAction):
		return http.StatusBadRequest
	case errors.Is(err, publisher.ErrNotConfigured):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

func (s *Server) sfStatus(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	snap, err := s.splatfest.Snapshot(r.Context(), r.URL.Query().Get("game"))
	if err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) sfDryRun(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	plan, ok := decodeSplatfestPlan(w, r)
	if !ok {
		return
	}
	res, err := s.splatfest.DryRun(r.Context(), plan)
	if err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) sfPropose(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	plan, ok := decodeSplatfestPlan(w, r)
	if !ok {
		return
	}
	dry, err := s.splatfest.DryRun(r.Context(), plan)
	if err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	a := publisher.Action{
		Tool:      publisher.ToolSplatfest,
		Category:  publisher.CatSplatfest,
		EventID:   "splatfest:publish:" + dry.Plan.Game + ":" + dry.Plan.ID,
		Splatfest: &dry.Plan,
	}
	out, err := s.publisher.Submit(r.Context(), approver(r), a, false)
	if err != nil {
		pubError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"mode":     out.Mode,
		"draft_id": out.DraftID,
		"dry_run":  dry,
	})
}

func (s *Server) sfPoll(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	sum, err := s.splatfest.PollOnce(r.Context(), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) sfCancelS3(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.splatfest.CancelS3(r.Context(), approver(r).Name, id); err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) sfRewardPreview(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	plan, ok := decodeSplatfestRewardPlan(w, r)
	if !ok {
		return
	}
	prev, err := s.splatfest.PreviewRewardGrant(r.Context(), plan)
	if err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, prev)
}

func (s *Server) sfRewardPropose(w http.ResponseWriter, r *http.Request) {
	if !s.sfCheck(w) {
		return
	}
	plan, ok := decodeSplatfestRewardPlan(w, r)
	if !ok {
		return
	}
	prev, err := s.splatfest.PreviewRewardGrant(r.Context(), plan)
	if err != nil {
		writeError(w, sfErrorStatus(err), err.Error())
		return
	}
	eventID := "splatfest:reward:" + prev.Plan.Game + ":" + prev.Plan.FestID + ":" + prev.Plan.ItemID
	if prev.Plan.WinnerOnly {
		eventID += ":winner"
	} else if prev.Plan.Team != "" {
		eventID += ":team:" + prev.Plan.Team
	}
	a := publisher.Action{
		Tool:            publisher.ToolSplatfestReward,
		Category:        publisher.CatSplatfest,
		EventID:         eventID,
		SplatfestReward: &prev.Plan,
	}
	out, err := s.publisher.Submit(r.Context(), approver(r), a, false)
	if err != nil {
		pubError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"mode":     out.Mode,
		"draft_id": out.DraftID,
		"preview":  prev,
	})
}
