// Package server exposes the harness over HTTP: health probes, diagnostic
// runs, model-guided investigations, and journal log intake.
package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"pakka/internal/chat"
	"pakka/internal/diagnostics"
	"pakka/internal/discord"
	"pakka/internal/eshop"
	"pakka/internal/investigate"
	"pakka/internal/liveevents"
	"pakka/internal/moderation"
	"pakka/internal/news"
	"pakka/internal/officialevents"
	"pakka/internal/ops"
	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/tickets"
)

// maxBody caps run requests; targets never come from the body.
const maxBody = 64 << 10

// Options wires the server dependencies. Model may be nil when agy CLI is
// not enabled; live investigations then report unavailable. LogWatcher
// may be nil; log intake then reports disabled. Shops may be empty; broken
// intake then reports disabled. Lander may be nil; landings then report
// disabled. Relay may be nil; the announce relay then reports disabled.
type Options struct {
	Metrics                *ops.Monitor
	Important, Exceptional investigate.Model
	ChannelModel           investigate.Model
	FairPlay               http.Handler
	Runner                 *diagnostics.Runner
	Investigator           *investigate.Investigator
	Model                  investigate.Model
	LogWatcher             *discord.LogWatcher
	Publisher              *publisher.Service      // nil = publisher API off
	Splatfest              *splatfest.Service      // nil = splatfest endpoints return 503
	LiveEvents             *liveevents.Service     // nil = live-event endpoints return 503
	OfficialEvents         *officialevents.Service // nil = official-event endpoints return 503
	Writer                 publisher.Writer        // drafts the weekly highlights; nil = plain list
	Chat                   *chat.Service
	Moderation             *moderation.Service // nil = moderation message ingest off
	ModActor               ModActor            // nil = staff moderation action HTTP endpoint returns 503
	ModIngestKey           string
	Tickets                *discord.TicketBridge // nil = unified ticket events off
	TicketResolver         *tickets.Client
	StaffFeed              *discord.StaffFeed
	TicketsIngestKey       string
	ReportSnapshot         string
	Triage                 *discord.TriageMonitor // nil = triage callbacks return 503
	T3CallbackKey          string
	Shops                  map[string]*eshop.BrokenTracker // console -> broken tracker
	Lander                 *news.Lander
	Relay                  discord.Sender
	MaxRuns                int
	Log                    *slog.Logger
}

// Server is the harness HTTP API.
type Server struct {
	metrics                *ops.Monitor
	important, exceptional investigate.Model
	channelModel           investigate.Model
	fairPlay               http.Handler
	runner                 *diagnostics.Runner
	investigator           *investigate.Investigator
	model                  investigate.Model
	logWatcher             *discord.LogWatcher
	publisher              *publisher.Service
	splatfest              *splatfest.Service
	events                 *liveevents.Service
	officialEvents         *officialevents.Service
	writer                 publisher.Writer
	chat                   *chat.Service
	moderation             *moderation.Service
	modActor               ModActor
	modIngestKey           string
	tickets                *discord.TicketBridge
	ticketResolver         *tickets.Client
	staffFeed              *discord.StaffFeed
	ticketsIngestKey       string
	reportSnapshot         string
	triage                 *discord.TriageMonitor
	t3CallbackKey          string
	shops                  map[string]*eshop.BrokenTracker
	lander                 *news.Lander
	relay                  discord.Sender
	sem                    chan struct{}
	log                    *slog.Logger
}

// New builds the server.
func New(opts Options) *Server {
	maxRuns := opts.MaxRuns
	if maxRuns < 1 {
		maxRuns = 1
	}
	return &Server{
		fairPlay: opts.FairPlay,
		runner:   opts.Runner, metrics: opts.Metrics, important: opts.Important, exceptional: opts.Exceptional,
		investigator:     opts.Investigator,
		model:            opts.Model,
		channelModel:     opts.ChannelModel,
		logWatcher:       opts.LogWatcher,
		publisher:        opts.Publisher,
		splatfest:        opts.Splatfest,
		events:           opts.LiveEvents,
		officialEvents:   opts.OfficialEvents,
		writer:           opts.Writer,
		chat:             opts.Chat,
		moderation:       opts.Moderation,
		modActor:         opts.ModActor,
		modIngestKey:     opts.ModIngestKey,
		tickets:          opts.Tickets,
		ticketResolver:   opts.TicketResolver,
		staffFeed:        opts.StaffFeed,
		ticketsIngestKey: opts.TicketsIngestKey,
		reportSnapshot:   opts.ReportSnapshot,
		triage:           opts.Triage,
		t3CallbackKey:    strings.TrimSpace(opts.T3CallbackKey),
		shops:            opts.Shops,
		lander:           opts.Lander,
		relay:            opts.Relay,
		sem:              make(chan struct{}, maxRuns),
		log:              opts.Log,
	}
}

// Handler returns the routed handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.fairPlay != nil {
		mux.Handle("POST /v1/fair-play", s.fairPlay)
	}
	staffActivity := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if s.ticketsIngestKey == "" || !keyEqual(r.Header.Get("Authorization"), "Bearer "+s.ticketsIngestKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.URL.Path == "/v1/staff/reports" {
			if s.reportSnapshot == "" {
				http.Error(w, "unavailable", 503)
				return
			}
			events := fluxerReports(s.reportSnapshot)
			if len(events) > 0 && events[0].ID == "fluxer-unavailable" {
				http.Error(w, "unavailable", 503)
				return
			}
			if events == nil {
				events = []discord.StaffEvent{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(events)
			return
		}
		if s.staffFeed == nil {
			http.Error(w, "unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.staffFeed.Events())
	}
	mux.HandleFunc("GET /v1/staff/activity", staffActivity)
	mux.HandleFunc("GET /v1/staff/reports", staffActivity)
	mux.HandleFunc("GET /v1/staff/moderation/cases", s.listStaffModCases)
	mux.HandleFunc("POST /v1/staff/moderation/cases/{id}/action", s.actStaffModCase)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.healthz)
	mux.HandleFunc("POST /v1/runs", s.createRun)
	mux.HandleFunc("POST /v1/investigations", s.createInvestigation)
	mux.HandleFunc("POST /v1/log-events", s.createLogEvent)
	mux.HandleFunc("POST /v1/moderation/messages", s.createModerationMessage)
	mux.HandleFunc("GET /v1/community/calendar", s.communityCalendar)
	mux.HandleFunc("POST /v1/moderation/community", s.assessCommunity)
	mux.HandleFunc("POST /v1/tickets/events", s.createTicketEvent)
	mux.HandleFunc("POST /v1/tickets/suggest", s.suggestTicket)
	mux.HandleFunc("POST /v1/tickets/assist", s.assistTicket)
	mux.HandleFunc("POST /v1/community/draft", s.channelDraft)
	mux.HandleFunc("POST /v1/staff/threads", s.staffThreads)
	mux.HandleFunc("POST /v1/triage/reports/{id}/thread", s.recordTriageT3Thread)
	mux.HandleFunc("POST /v1/triage/reports/{id}/followup", s.postTriageT3Followup)
	s.registerPublisher(mux)
	s.registerSplatfest(mux)
	s.registerEvents(mux)
	s.registerOfficialEvents(mux)
	if s.chat != nil && s.chat.Enabled() {
		s.chat.Mount(mux)
	}
	mux.HandleFunc("POST /v1/shop/broken", s.createShopBroken)
	mux.HandleFunc("POST /v1/eshop-broken", s.createEshopBroken) // alias: console=switch
	mux.HandleFunc("POST /v1/land", s.createLanding)
	mux.HandleFunc("POST /v1/announce", s.createAnnounce)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type runRequest struct {
	Mode     string `json:"mode"`
	Scenario string `json:"scenario"`
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	var req runRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("bad request: %s", err))
		return
	}
	mode := diagnostics.Mode(req.Mode)
	if !mode.Valid() {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown mode %q (want fixture|live)", req.Mode))
		return
	}
	scenario := req.Scenario
	if scenario == "" {
		scenario = "all-pass"
		if mode == diagnostics.ModeLive {
			scenario = "live"
		}
	}
	if !s.acquire(r) {
		writeError(w, http.StatusServiceUnavailable, "server busy")
		return
	}
	defer s.release()
	run, err := s.runner.Run(r.Context(), mode, scenario, nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("run finished", "run_id", run.RunID, "mode", run.Mode, "scenario", run.Scenario)
	writeJSON(w, http.StatusOK, run)
}

type investigationRequest struct {
	Mode     string `json:"mode"`
	Scenario string `json:"scenario"`
	Symptoms string `json:"symptoms"`
}

type investigationResponse struct {
	Finding investigate.Finding `json:"finding"`
	Results []resultView        `json:"results"`
}

type resultView struct {
	CheckID string `json:"check_id"`
	Outcome string `json:"outcome"`
	Summary string `json:"summary"`
}

func (s *Server) createInvestigation(w http.ResponseWriter, r *http.Request) {
	var req investigationRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("bad request: %s", err))
		return
	}
	mode := diagnostics.Mode(req.Mode)
	if !mode.Valid() {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown mode %q (want fixture|live)", req.Mode))
		return
	}
	symptoms := req.Symptoms
	if symptoms == "" {
		symptoms = "unspecified connection problem"
	}
	var model investigate.Model
	switch mode {
	case diagnostics.ModeFixture:
		scenario := req.Scenario
		if scenario == "" {
			scenario = "all-pass"
		}
		script, ok := investigate.ScriptFor(scenario)
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown scenario %q", scenario))
			return
		}
		model = script
	case diagnostics.ModeLive:
		if s.model == nil {
			writeError(w, http.StatusServiceUnavailable, "agy CLI model not configured")
			return
		}
		model = s.model
	}
	if !s.acquire(r) {
		writeError(w, http.StatusServiceUnavailable, "server busy")
		return
	}
	defer s.release()
	finding, results, err := s.investigator.Run(r.Context(), model, symptoms)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("investigation failed: %s", err))
		return
	}
	s.log.Info("investigation finished", "diagnosis", finding.Diagnosis, "mode", req.Mode)
	resp := investigationResponse{Finding: finding}
	for _, res := range results {
		resp.Results = append(resp.Results, resultView{CheckID: res.CheckID, Outcome: string(res.Outcome), Summary: res.Summary})
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) acquire(r *http.Request) bool {
	select {
	case s.sem <- struct{}{}:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (s *Server) release() { <-s.sem }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
