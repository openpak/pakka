package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"pakka/internal/officialevents"
	"pakka/internal/publisher"
)

func (s *Server) registerOfficialEvents(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/official-events/status", s.pubAuth(s.handleOfficialEventsStatus))
	mux.HandleFunc("GET /v1/official-events/series", s.pubAuth(s.handleOfficialEventsListSeries))
	mux.HandleFunc("POST /v1/official-events/series", s.pubAuth(s.handleOfficialEventsUpsertSeries))
	mux.HandleFunc("DELETE /v1/official-events/series/{id}", s.pubAuth(s.handleOfficialEventsDeleteSeries))
	mux.HandleFunc("POST /v1/official-events/dry-run", s.pubAuth(s.handleOfficialEventsDryRun))
	mux.HandleFunc("POST /v1/official-events/propose", s.pubAuth(s.handleOfficialEventsPropose))
	mux.HandleFunc("POST /v1/official-events/tick", s.pubAuth(s.handleOfficialEventsTick))
	mux.HandleFunc("POST /v1/official-events/visit", s.pubAuth(s.handleOfficialEventsSetVisit))
	mux.HandleFunc("DELETE /v1/official-events/visit", s.pubAuth(s.handleOfficialEventsClearVisit))
}

func (s *Server) requireOfficialEvents(w http.ResponseWriter) bool {
	if s.officialEvents == nil {
		writeError(w, http.StatusServiceUnavailable, "official events orchestrator is disabled")
		return false
	}
	return true
}

func (s *Server) handleOfficialEventsStatus(w http.ResponseWriter, _ *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.officialEvents.Snapshot())
}

func (s *Server) handleOfficialEventsListSeries(w http.ResponseWriter, _ *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": s.officialEvents.ListSeries()})
}

func (s *Server) handleOfficialEventsUpsertSeries(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	var sr officialevents.WeekendSeries
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&sr); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	saved, err := s.officialEvents.UpsertSeries(sr)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleOfficialEventsDeleteSeries(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	deleted, err := s.officialEvents.DeleteSeries(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "series not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func decodeOfficialGiftPlan(w http.ResponseWriter, r *http.Request) (publisher.OfficialGiftPlan, bool) {
	var plan publisher.OfficialGiftPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return plan, false
	}
	if err := plan.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return plan, false
	}
	return plan, true
}

func (s *Server) handleOfficialEventsDryRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	plan, ok := decodeOfficialGiftPlan(w, r)
	if !ok {
		return
	}
	out, err := s.officialEvents.DryRun(r.Context(), plan)
	if err != nil {
		var he *officialevents.HTTPError
		status := http.StatusBadRequest
		if errors.As(err, &he) && he.Status >= 500 {
			status = http.StatusBadGateway
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleOfficialEventsPropose(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	plan, ok := decodeOfficialGiftPlan(w, r)
	if !ok {
		return
	}
	dry, err := s.officialEvents.DryRun(r.Context(), plan)
	if err != nil {
		var he *officialevents.HTTPError
		status := http.StatusBadRequest
		if errors.As(err, &he) && he.Status >= 500 {
			status = http.StatusBadGateway
		}
		writeError(w, status, "dry-run failed: "+err.Error())
		return
	}
	act := publisher.Action{
		Tool:         publisher.ToolOfficialGift,
		Category:     publisher.CatLiveEvent,
		EventID:      plan.EventID,
		OfficialGift: &plan,
	}
	out, err := s.publisher.Submit(r.Context(), approver(r), act, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"mode":     out.Mode,
		"draft_id": out.DraftID,
		"dry_run":  dry,
	})
}

func (s *Server) handleOfficialEventsTick(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	sum, err := s.officialEvents.Tick(r.Context(), time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleOfficialEventsSetVisit(w http.ResponseWriter, r *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	var v officialevents.HostedVisit
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&v); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	saved, err := s.officialEvents.SetHostedVisit(v)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleOfficialEventsClearVisit(w http.ResponseWriter, _ *http.Request) {
	if !s.requireOfficialEvents(w) {
		return
	}
	if err := s.officialEvents.ClearHostedVisit(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
}
