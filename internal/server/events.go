package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"pakka/internal/liveevents"
	"pakka/internal/publisher"
)

func (s *Server) registerEvents(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/events/status", s.pubAuth(s.handleEventsStatus))
	mux.HandleFunc("POST /v1/events/dry-run", s.pubAuth(s.handleEventsDryRun))
	mux.HandleFunc("POST /v1/events/preflight", s.pubAuth(s.preflight))
	mux.HandleFunc("POST /v1/events/propose", s.pubAuth(s.handleEventsPropose))
	mux.HandleFunc("POST /v1/events/reward/preview", s.pubAuth(s.handleEventsRewardPreview))
	mux.HandleFunc("POST /v1/events/reward/propose", s.pubAuth(s.handleEventsRewardPropose))
	mux.HandleFunc("POST /v1/events/poll", s.pubAuth(s.handleEventsPoll))
	mux.HandleFunc("DELETE /v1/events/{kind}/{id}", s.pubAuth(s.handleEventsCancel))
}

func (s *Server) requireLiveEvents(w http.ResponseWriter) bool {
	if s.events == nil {
		writeError(w, http.StatusServiceUnavailable, "live events monitoring is disabled")
		return false
	}
	return true
}

func (s *Server) handleEventsStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	snap, err := s.events.Snapshot(r.Context(), r.URL.Query().Get("kind"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func decodeEventPlan(w http.ResponseWriter, r *http.Request) (publisher.EventPlan, bool) {
	var plan publisher.EventPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return plan, false
	}
	if err := plan.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return plan, false
	}
	return plan, true
}

func (s *Server) handleEventsDryRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	plan, ok := decodeEventPlan(w, r)
	if !ok {
		return
	}
	dry, err := s.events.DryRun(r.Context(), plan)
	if err != nil {
		var he *liveevents.HTTPError
		status := http.StatusBadRequest
		if errors.As(err, &he) && he.Status >= 500 {
			status = http.StatusBadGateway
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, dry)
}

func (s *Server) handleEventsPropose(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	plan, ok := decodeEventPlan(w, r)
	if !ok {
		return
	}
	dry, err := s.events.DryRun(r.Context(), plan)
	if err != nil {
		var he *liveevents.HTTPError
		status := http.StatusBadRequest
		if errors.As(err, &he) && he.Status >= 500 {
			status = http.StatusBadGateway
		}
		writeError(w, status, "dry-run failed: "+err.Error())
		return
	}
	act := publisher.Action{
		Tool:      publisher.ToolEventPublish,
		Category:  publisher.EventKindCategory(plan.Kind),
		EventID:   "event:publish:" + plan.Kind + ":" + strings.TrimSpace(dry.ID),
		LiveEvent: &plan,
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

func (s *Server) handleEventsRewardPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	var plan publisher.EventRewardPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	prev, err := s.events.PreviewRewardGrant(r.Context(), plan)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, prev)
}

func (s *Server) handleEventsRewardPropose(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	var plan publisher.EventRewardPlan
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&plan); err != nil {
		writeError(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	prev, err := s.events.PreviewRewardGrant(r.Context(), plan)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	act := publisher.Action{
		Tool:            publisher.ToolEventReward,
		Category:        publisher.EventKindCategory(prev.Plan.Kind),
		EventID:         "event:reward:" + prev.Plan.Kind + ":" + prev.Plan.EventID + ":" + prev.Plan.ItemID,
		LiveEventReward: &prev.Plan,
	}
	out, err := s.publisher.Submit(r.Context(), approver(r), act, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"mode":     out.Mode,
		"draft_id": out.DraftID,
		"preview":  prev,
	})
}

func (s *Server) handleEventsPoll(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	sum, err := s.events.PollOnce(r.Context(), time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleEventsCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	kind := strings.TrimSpace(r.PathValue("kind"))
	id := strings.TrimSpace(r.PathValue("id"))
	if kind == "" || id == "" {
		writeError(w, http.StatusBadRequest, "event kind and id are required")
		return
	}
	if err := s.events.Cancel(r.Context(), approver(r).Name, kind, id); err != nil {
		var he *liveevents.HTTPError
		if errors.As(err, &he) && he.Status == http.StatusNotFound {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true, "kind": kind, "id": id})
}

// A read-only staff preview. Missing backend data must not look like a clean calendar.
func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	if !s.requireLiveEvents(w) {
		return
	}
	var input struct {
		Start  time.Time                  `json:"start"`
		End    time.Time                  `json:"end"`
		Image  string                     `json:"image_url"`
		Reward *publisher.EventRewardPlan `json:"reward"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Start.IsZero() || !input.End.After(input.Start) {
		writeError(w, 400, "expected start and later end")
		return
	}
	if input.Reward != nil {
		if err := input.Reward.Validate(); err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	feed := s.calendar(r.Context())
	overlaps := []calendarEntry{}
	for _, event := range feed.Events {
		if event.Start.Before(input.End) && input.Start.Before(event.End) {
			overlaps = append(overlaps, event)
		}
	}
	result := map[string]any{"conflicts": overlaps, "offline": feed.Offline, "artwork": "missing", "eligibility": "no reward selected"}
	if strings.TrimSpace(input.Image) != "" {
		result["artwork"] = "unavailable"
		if s.publisher != nil {
			if _, err := s.publisher.FetchImage(r.Context(), input.Image); err == nil {
				result["artwork"] = "available"
			}
		}
	}
	if input.Reward != nil {
		result["eligibility"] = "unavailable"
		if preview, err := s.events.PreviewRewardGrant(r.Context(), *input.Reward); err == nil && preview.OK {
			result["eligibility"] = preview.EligibleCount
		}
	}
	writeJSON(w, 200, result)
}
