package officialevents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

const stateDocName = "official_events"

// GiftRotationItem is one item/postcard entry cycled weekly by a WeekendSeries.
type GiftRotationItem struct {
	Title         string `json:"title,omitempty"`
	Header        string `json:"header,omitempty"`
	Body          string `json:"body,omitempty"`
	Footer        string `json:"footer,omitempty"`
	StationeryID  uint16 `json:"stationery_id,omitempty"`
	ItemID        uint16 `json:"item_id,omitempty"`
	RemakeID      *int16 `json:"remake_id,omitempty"`
	ItemFreeParam uint32 `json:"item_free_param,omitempty"`
	MessageLabel  string `json:"message_label,omitempty"`
}

// WeekendSeries defines a recurring PakkaOfficial weekend gift drop. Each week,
// LeadHours before the weekend window starts (default 48h), Pakka runs a DryRun
// preview and queues one draft into publisher-queue for staff approval.
type WeekendSeries struct {
	ID            string             `json:"id"`
	Game          string             `json:"game"`
	Title         string             `json:"title"`
	Enabled       bool               `json:"enabled"`
	Weekday       time.Weekday       `json:"weekday"`        // default Saturday (6)
	StartHourUTC  int                `json:"start_hour_utc"` // default 12
	DurationHours int                `json:"duration_hours"` // default 48
	LeadHours     int                `json:"lead_hours"`     // default 48
	Channel       string             `json:"channel,omitempty"`
	SenderName    string             `json:"sender_name,omitempty"`
	IslandName    string             `json:"island_name,omitempty"`
	Lang          string             `json:"lang,omitempty"`
	Header        string             `json:"header,omitempty"`
	Body          string             `json:"body,omitempty"`
	Footer        string             `json:"footer,omitempty"`
	StationeryID  uint16             `json:"stationery_id,omitempty"`
	Rotation      []GiftRotationItem `json:"rotation"`
	Announce      bool               `json:"announce"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// Validate normalizes defaults and validates a WeekendSeries.
func (w *WeekendSeries) Validate() error {
	if w == nil {
		return errors.New("series is required")
	}
	w.ID = strings.TrimSpace(w.ID)
	if w.ID == "" || strings.Contains(w.ID, "/") || strings.ContainsAny(w.ID, " \t\n\r") {
		return errors.New("series id is required and must not contain spaces or '/'")
	}
	w.Game = strings.ToLower(strings.TrimSpace(w.Game))
	if w.Game == "" {
		w.Game = "acnh"
	}
	if w.Game != "acnh" {
		return fmt.Errorf("unsupported game %q (want acnh)", w.Game)
	}
	w.Title = strings.TrimSpace(w.Title)
	if w.Title == "" {
		w.Title = "Pakka Weekend Gift"
	}
	if w.Weekday < time.Sunday || w.Weekday > time.Saturday {
		w.Weekday = time.Saturday
	}
	if w.StartHourUTC < 0 || w.StartHourUTC > 23 {
		return errors.New("start_hour_utc must be 0..23")
	}
	if w.DurationHours <= 0 {
		w.DurationHours = 48
	}
	if w.LeadHours <= 0 {
		w.LeadHours = 48
	}
	w.Channel = strings.ToLower(strings.TrimSpace(w.Channel))
	if w.Channel == "" {
		w.Channel = "message_cards"
	}
	if w.Channel != "message_cards" && w.Channel != "rewards" {
		return errors.New("channel must be message_cards or rewards")
	}
	if len(w.Rotation) == 0 {
		return errors.New("rotation must contain at least one gift item")
	}
	for i, item := range w.Rotation {
		if w.Channel == "rewards" && (item.ItemID == 0 || item.ItemID == 0xfffe) {
			return fmt.Errorf("rotation[%d]: rewards channel requires non-empty item_id", i)
		}
		if w.Channel == "message_cards" && strings.TrimSpace(item.Body) == "" && strings.TrimSpace(w.Body) == "" {
			return fmt.Errorf("rotation[%d]: message_cards channel requires body text (on item or series)", i)
		}
	}
	return nil
}

// ScheduledDrop tracks an approved official gift drop (either waiting for its
// StartAt window or already delivered).
type ScheduledDrop struct {
	EventID     string                     `json:"event_id"`
	Plan        publisher.OfficialGiftPlan `json:"plan"`
	Status      string                     `json:"status"` // "scheduled", "delivered", "failed"
	ApprovedBy  string                     `json:"approved_by"`
	ApprovedAt  time.Time                  `json:"approved_at"`
	DeliveredAt *time.Time                 `json:"delivered_at,omitempty"`
	Outcome     *GiftDropOutcome           `json:"outcome,omitempty"`
	LastError   string                     `json:"last_error,omitempty"`
}

// HostedVisit represents an optional live or upcoming PakkaOfficial hosted
// island visit or game lobby (surfaced on status and the community calendar).
type HostedVisit struct {
	ID       string    `json:"id"`
	Game     string    `json:"game"`
	Title    string    `json:"title"`
	HostCode string    `json:"host_code,omitempty"`
	Note     string    `json:"note,omitempty"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

// CalendarEvent is the sanitized public calendar view of an approved official
// weekend drop or hosted visit.
type CalendarEvent struct {
	ID     string
	Game   string
	Title  string
	Detail string
	Start  time.Time
	End    time.Time
}

type persistedState struct {
	Series    map[string]WeekendSeries `json:"series"`
	Drafted   map[string]string        `json:"drafted"` // event_id -> draft_id
	Scheduled map[string]ScheduledDrop `json:"scheduled"`
	Visit     *HostedVisit             `json:"visit,omitempty"`
}

// TickSummary reports what one scheduler tick drafted and delivered.
type TickSummary struct {
	CheckedAt    time.Time `json:"checked_at"`
	Drafted      []string  `json:"drafted,omitempty"`
	Delivered    []string  `json:"delivered,omitempty"`
	Errors       []string  `json:"errors,omitempty"`
	ActiveSeries int       `json:"active_series"`
	PendingDrops int       `json:"pending_drops"`
}

// StatusSnapshot is returned by GET /v1/official-events/status.
type StatusSnapshot struct {
	CheckedAt time.Time       `json:"checked_at"`
	Adapters  map[string]bool `json:"adapters"`
	Series    []WeekendSeries `json:"series"`
	Drops     []ScheduledDrop `json:"drops"`
	Visit     *HostedVisit    `json:"visit,omitempty"`
}

// Options wires the official events orchestrator.
type Options struct {
	Adapters  []GiftDropAdapter
	Publisher *publisher.Service
	Store     *store.Store
	Log       *slog.Logger
}

// Service manages recurring PakkaOfficial weekend gift drops and hosted visits.
type Service struct {
	adapters map[string]GiftDropAdapter
	pub      *publisher.Service
	st       *store.Store
	log      *slog.Logger
	nowFn    func() time.Time

	mu    sync.Mutex
	state persistedState
}

// New constructs a Service and loads persisted series/schedule state.
func New(opts Options) (*Service, error) {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	adapters := make(map[string]GiftDropAdapter, len(opts.Adapters))
	for _, a := range opts.Adapters {
		if a != nil {
			adapters[strings.ToLower(a.Game())] = a
		}
	}
	s := &Service{
		adapters: adapters,
		pub:      opts.Publisher,
		st:       opts.Store,
		log:      log,
		nowFn:    time.Now,
		state: persistedState{
			Series:    map[string]WeekendSeries{},
			Drafted:   map[string]string{},
			Scheduled: map[string]ScheduledDrop{},
		},
	}
	if s.st != nil {
		if err := s.st.Doc(stateDocName).Load(&s.state); err != nil {
			return nil, fmt.Errorf("load official_events state: %w", err)
		}
		if s.state.Series == nil {
			s.state.Series = map[string]WeekendSeries{}
		}
		if s.state.Drafted == nil {
			s.state.Drafted = map[string]string{}
		}
		if s.state.Scheduled == nil {
			s.state.Scheduled = map[string]ScheduledDrop{}
		}
	}
	return s, nil
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) saveLocked() error {
	if s.st == nil {
		return nil
	}
	return s.st.Doc(stateDocName).Save(s.state)
}

// Enabled reports whether at least one configured adapter is registered.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	for _, a := range s.adapters {
		if a.Configured() {
			return true
		}
	}
	return false
}

func (s *Service) adapterFor(game string) (GiftDropAdapter, error) {
	a, ok := s.adapters[strings.ToLower(strings.TrimSpace(game))]
	if !ok || !a.Configured() {
		return nil, fmt.Errorf("official gift adapter for %q is not configured", game)
	}
	return a, nil
}

// DryRun validates a plan and previews recipient counts without writing any
// game-server state.
func (s *Service) DryRun(ctx context.Context, plan publisher.OfficialGiftPlan) (GiftDropOutcome, error) {
	if err := plan.Validate(); err != nil {
		return GiftDropOutcome{}, err
	}
	a, err := s.adapterFor(plan.Game)
	if err != nil {
		return GiftDropOutcome{}, err
	}
	return a.DryRun(ctx, plan)
}

// ExecuteOfficialGift implements publisher.OfficialGiftBackend. Called by the
// publisher service when a staff member approves a ToolOfficialGift draft.
func (s *Service) ExecuteOfficialGift(ctx context.Context, actor string, plan publisher.OfficialGiftPlan) (publisher.Result, error) {
	if err := plan.Validate(); err != nil {
		return publisher.Result{}, err
	}
	a, err := s.adapterFor(plan.Game)
	if err != nil {
		return publisher.Result{}, err
	}
	now := s.now()

	// If StartAt is in the future, schedule for delivery at StartAt so staff can
	// approve 48h ahead and let the weekend window trigger automatically.
	if plan.StartAt != nil && plan.StartAt.UTC().After(now) {
		s.mu.Lock()
		s.state.Scheduled[plan.EventID] = ScheduledDrop{
			EventID:    plan.EventID,
			Plan:       plan,
			Status:     "scheduled",
			ApprovedBy: actor,
			ApprovedAt: now,
		}
		err := s.saveLocked()
		s.mu.Unlock()
		if err != nil {
			return publisher.Result{}, err
		}
		return publisher.Result{
			Status: "scheduled",
			Detail: "scheduled for " + plan.StartAt.UTC().Format(time.RFC3339),
			Refs: map[string]string{
				"game":     plan.Game,
				"event":    plan.EventID,
				"start_at": plan.StartAt.UTC().Format(time.RFC3339),
			},
		}, nil
	}

	out, err := a.Deliver(ctx, plan)
	if err != nil {
		return publisher.Result{}, err
	}
	doneAt := s.now()
	s.mu.Lock()
	s.state.Scheduled[plan.EventID] = ScheduledDrop{
		EventID:     plan.EventID,
		Plan:        plan,
		Status:      "delivered",
		ApprovedBy:  actor,
		ApprovedAt:  now,
		DeliveredAt: &doneAt,
		Outcome:     &out,
	}
	_ = s.saveLocked()
	s.mu.Unlock()

	return publisher.Result{
		Status: "published",
		Refs: map[string]string{
			"game":            plan.Game,
			"event":           plan.EventID,
			"delivered":       strconv.Itoa(out.DeliveredCount),
			"skipped_opt_out": strconv.Itoa(out.SkippedOptOutCount),
		},
	}, nil
}

// UpsertSeries creates or updates a recurring weekend drop series.
func (s *Service) UpsertSeries(series WeekendSeries) (WeekendSeries, error) {
	if err := series.Validate(); err != nil {
		return WeekendSeries{}, err
	}
	series.UpdatedAt = s.now()
	s.mu.Lock()
	s.state.Series[series.ID] = series
	err := s.saveLocked()
	s.mu.Unlock()
	return series, err
}

// DeleteSeries removes a recurring series by ID.
func (s *Service) DeleteSeries(id string) (bool, error) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	_, ok := s.state.Series[id]
	if ok {
		delete(s.state.Series, id)
		err := s.saveLocked()
		s.mu.Unlock()
		return true, err
	}
	s.mu.Unlock()
	return false, nil
}

// ListSeries returns all configured recurring series in stable ID order.
func (s *Service) ListSeries() []WeekendSeries {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]WeekendSeries, 0, len(s.state.Series))
	for _, sr := range s.state.Series {
		out = append(out, sr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SetHostedVisit sets the current or upcoming PakkaOfficial hosted visit/lobby.
func (s *Service) SetHostedVisit(v HostedVisit) (HostedVisit, error) {
	v.Game = strings.ToLower(strings.TrimSpace(v.Game))
	if v.Game == "" {
		v.Game = "acnh"
	}
	v.Title = strings.TrimSpace(v.Title)
	if v.Title == "" {
		return HostedVisit{}, errors.New("visit title is required")
	}
	if v.StartsAt.IsZero() {
		v.StartsAt = s.now()
	}
	if v.EndsAt.IsZero() || !v.EndsAt.After(v.StartsAt) {
		return HostedVisit{}, errors.New("ends_at must be after starts_at")
	}
	if strings.TrimSpace(v.ID) == "" {
		v.ID = fmt.Sprintf("visit-%d", v.StartsAt.UTC().Unix())
	}
	s.mu.Lock()
	cp := v
	s.state.Visit = &cp
	err := s.saveLocked()
	s.mu.Unlock()
	return v, err
}

// ClearHostedVisit clears the active hosted visit banner.
func (s *Service) ClearHostedVisit() error {
	s.mu.Lock()
	s.state.Visit = nil
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// Snapshot returns full operational status for GET /v1/official-events/status.
func (s *Service) Snapshot() StatusSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	adapters := make(map[string]bool, len(s.adapters))
	for k, a := range s.adapters {
		adapters[k] = a.Configured()
	}
	series := make([]WeekendSeries, 0, len(s.state.Series))
	for _, sr := range s.state.Series {
		series = append(series, sr)
	}
	sort.Slice(series, func(i, j int) bool { return series[i].ID < series[j].ID })
	drops := make([]ScheduledDrop, 0, len(s.state.Scheduled))
	for _, dr := range s.state.Scheduled {
		drops = append(drops, dr)
	}
	sort.Slice(drops, func(i, j int) bool { return drops[i].ApprovedAt.After(drops[j].ApprovedAt) })
	var visit *HostedVisit
	if s.state.Visit != nil {
		cp := *s.state.Visit
		visit = &cp
	}
	return StatusSnapshot{
		CheckedAt: s.now(),
		Adapters:  adapters,
		Series:    series,
		Drops:     drops,
		Visit:     visit,
	}
}

// CalendarEntries returns sanitized upcoming/active approved official drops and
// hosted visits for Pakka's community calendar feed.
func (s *Service) CalendarEntries(now time.Time) []CalendarEvent {
	if s == nil {
		return nil
	}
	now = now.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []CalendarEvent
	for _, dr := range s.state.Scheduled {
		if dr.Status != "scheduled" && dr.Status != "delivered" {
			continue
		}
		if dr.Plan.StartAt == nil || dr.Plan.EndAt == nil || !dr.Plan.EndAt.After(now) {
			continue
		}
		title := dr.Plan.Title
		if title == "" {
			title = "Pakka Weekend Gift"
		}
		out = append(out, CalendarEvent{
			ID:     dr.EventID,
			Game:   displayGameName(dr.Plan.Game),
			Title:  title,
			Detail: "Official weekend gift from PakkaOfficial",
			Start:  dr.Plan.StartAt.UTC(),
			End:    dr.Plan.EndAt.UTC(),
		})
	}
	if s.state.Visit != nil && s.state.Visit.EndsAt.After(now) {
		detail := s.state.Visit.Note
		if s.state.Visit.HostCode != "" {
			if detail != "" {
				detail = s.state.Visit.HostCode + " · " + detail
			} else {
				detail = s.state.Visit.HostCode
			}
		}
		out = append(out, CalendarEvent{
			ID:     "visit:" + s.state.Visit.ID,
			Game:   displayGameName(s.state.Visit.Game),
			Title:  s.state.Visit.Title,
			Detail: detail,
			Start:  s.state.Visit.StartsAt.UTC(),
			End:    s.state.Visit.EndsAt.UTC(),
		})
	}
	return out
}

func displayGameName(game string) string {
	switch strings.ToLower(game) {
	case "acnh":
		return "Animal Crossing: New Horizons"
	default:
		return game
	}
}

// Run ticks the scheduler at interval until ctx is cancelled.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if _, err := s.Tick(ctx, s.now()); err != nil {
		s.log.Warn("official events initial tick failed", "err", err)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.Tick(ctx, s.now()); err != nil {
				s.log.Warn("official events tick failed", "err", err)
			}
		}
	}
}

// Tick evaluates all enabled WeekendSeries (auto-drafting upcoming occurrences
// within LeadHours into publisher-queue for 1 staff approval) and delivers any
// approved ScheduledDrop whose StartAt window has arrived.
func (s *Service) Tick(ctx context.Context, now time.Time) (TickSummary, error) {
	now = now.UTC()
	sum := TickSummary{CheckedAt: now}

	// Phase 1: auto-draft upcoming occurrences within LeadHours.
	seriesList := s.ListSeries()
	for _, sr := range seriesList {
		if !sr.Enabled {
			continue
		}
		sum.ActiveSeries++
		startAt, endAt := nextOccurrenceWindow(sr, now)
		leadAt := startAt.Add(-time.Duration(sr.LeadHours) * time.Hour)
		if now.Before(leadAt) || !now.Before(endAt) {
			continue
		}
		isoYear, isoWeek := startAt.ISOWeek()
		eventID := fmt.Sprintf("official:%s:%04d-W%02d", sr.ID, isoYear, isoWeek)

		s.mu.Lock()
		alreadyDrafted := s.state.Drafted[eventID] != ""
		_, alreadyScheduled := s.state.Scheduled[eventID]
		s.mu.Unlock()
		if alreadyDrafted || alreadyScheduled {
			continue
		}
		if s.pub == nil {
			continue
		}

		plan := buildSeriesPlan(sr, eventID, isoWeek, startAt, endAt)
		if _, err := s.DryRun(ctx, plan); err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("dry-run %s: %v", eventID, err))
			continue
		}
		out, err := s.pub.Submit(ctx, publisher.System("official-events"), publisher.Action{
			Tool:         publisher.ToolOfficialGift,
			Category:     publisher.CatLiveEvent,
			EventID:      eventID,
			OfficialGift: &plan,
		}, false)
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("draft %s: %v", eventID, err))
			continue
		}
		s.mu.Lock()
		s.state.Drafted[eventID] = out.DraftID
		_ = s.saveLocked()
		s.mu.Unlock()
		sum.Drafted = append(sum.Drafted, eventID)
	}

	// Phase 2: deliver any approved scheduled drop whose StartAt <= now.
	s.mu.Lock()
	var due []ScheduledDrop
	for _, dr := range s.state.Scheduled {
		if dr.Status == "scheduled" {
			sum.PendingDrops++
			if dr.Plan.StartAt == nil || !dr.Plan.StartAt.UTC().After(now) {
				due = append(due, dr)
			}
		}
	}
	s.mu.Unlock()

	sort.Slice(due, func(i, j int) bool { return due[i].EventID < due[j].EventID })
	for _, dr := range due {
		if s.pub != nil && s.pub.Killed() {
			sum.Errors = append(sum.Errors, fmt.Sprintf("deliver %s skipped: publisher kill switch engaged", dr.EventID))
			continue
		}
		a, err := s.adapterFor(dr.Plan.Game)
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("deliver %s: %v", dr.EventID, err))
			continue
		}
		out, err := a.Deliver(ctx, dr.Plan)
		if err != nil {
			s.mu.Lock()
			if cur, ok := s.state.Scheduled[dr.EventID]; ok {
				cur.LastError = err.Error()
				s.state.Scheduled[dr.EventID] = cur
				_ = s.saveLocked()
			}
			s.mu.Unlock()
			sum.Errors = append(sum.Errors, fmt.Sprintf("deliver %s: %v", dr.EventID, err))
			continue
		}
		doneAt := s.now()
		s.mu.Lock()
		dr.Status = "delivered"
		dr.DeliveredAt = &doneAt
		dr.Outcome = &out
		dr.LastError = ""
		s.state.Scheduled[dr.EventID] = dr
		_ = s.saveLocked()
		s.mu.Unlock()
		sum.Delivered = append(sum.Delivered, dr.EventID)
	}
	return sum, nil
}

// nextOccurrenceWindow returns the current (if still active) or next upcoming
// [startAt, endAt) UTC window for a weekly series relative to now.
func nextOccurrenceWindow(sr WeekendSeries, now time.Time) (time.Time, time.Time) {
	now = now.UTC()
	dur := time.Duration(sr.DurationHours) * time.Hour
	// Start from this week's anchor weekday at StartHourUTC.
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), sr.StartHourUTC, 0, 0, 0, time.UTC)
	diff := int(sr.Weekday) - int(now.Weekday())
	cand := todayStart.AddDate(0, 0, diff)
	// Check previous week's window in case it spans across today (e.g. Saturday 12:00 -> Monday 12:00).
	prev := cand.AddDate(0, 0, -7)
	if !now.Before(prev) && now.Before(prev.Add(dur)) {
		return prev, prev.Add(dur)
	}
	// If cand's window already ended, advance by 7 days.
	if !now.Before(cand.Add(dur)) {
		cand = cand.AddDate(0, 0, 7)
	}
	return cand, cand.Add(dur)
}

func buildSeriesPlan(sr WeekendSeries, eventID string, isoWeek int, startAt, endAt time.Time) publisher.OfficialGiftPlan {
	item := sr.Rotation[(isoWeek-1+len(sr.Rotation))%len(sr.Rotation)]
	title := item.Title
	if title == "" {
		title = sr.Title
	}
	header := item.Header
	if header == "" {
		header = sr.Header
	}
	body := item.Body
	if body == "" {
		body = sr.Body
	}
	footer := item.Footer
	if footer == "" {
		footer = sr.Footer
	}
	stationery := item.StationeryID
	if stationery == 0 {
		stationery = sr.StationeryID
	}
	sAt := startAt.UTC()
	eAt := endAt.UTC()
	return publisher.OfficialGiftPlan{
		Game:          sr.Game,
		EventID:       eventID,
		SeriesID:      sr.ID,
		Title:         title,
		Channel:       sr.Channel,
		SenderName:    sr.SenderName,
		IslandName:    sr.IslandName,
		Lang:          sr.Lang,
		Header:        header,
		Body:          body,
		Footer:        footer,
		StationeryID:  stationery,
		ItemID:        item.ItemID,
		RemakeID:      item.RemakeID,
		ItemFreeParam: item.ItemFreeParam,
		MessageLabel:  item.MessageLabel,
		TargetMode:    "all_active",
		StartAt:       &sAt,
		EndAt:         &eAt,
		Announce:      sr.Announce,
	}
}
