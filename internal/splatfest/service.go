package splatfest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

// Options wires the Splatfest watcher and publish orchestration service.
type Options struct {
	S1              *S1Client
	S2              *S2Client
	S3              *S3Client
	Rewards         *RewardsClient
	Publisher       *publisher.Service
	Store           *store.Store
	Announce        func(channel, msg string) error
	AnnounceChannel string
	AlertsChannel   string
	Communities     map[string]string // "s1"|"s2"|"s3" -> OpenVerse community name
	Log             *slog.Logger
	Now             func() time.Time
}

type watchState struct {
	Baselined bool            `json:"baselined"`
	Notified  map[string]bool `json:"notified"`
}

// Service coordinates Splatfest status, dry-run validation, approved publishing,
// cancellation, and lifecycle announcements across S1, S2, and S3.
type Service struct {
	s1          *S1Client
	s2          *S2Client
	s3          *S3Client
	rewards     *RewardsClient
	pub         *publisher.Service
	doc         store.Doc
	mu          sync.Mutex
	state       watchState
	announce    func(channel, msg string) error
	announceCh  string
	alertsCh    string
	communities map[string]string
	log         *slog.Logger
	now         func() time.Time
}

// New builds the Splatfest service and loads persisted watcher notification state.
func New(opts Options) (*Service, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	comms := map[string]string{
		"s1": "Splatoon",
		"s2": "Splatoon 2",
		"s3": "Splatoon 3",
	}
	for k, v := range opts.Communities {
		if strings.TrimSpace(v) != "" {
			comms[strings.ToLower(k)] = strings.TrimSpace(v)
		}
	}
	doc := opts.Store.Doc("splatfest-watch")
	st := watchState{Notified: map[string]bool{}}
	if err := doc.Load(&st); err != nil {
		return nil, fmt.Errorf("splatfest watch state: %w", err)
	}
	if st.Notified == nil {
		st.Notified = map[string]bool{}
	}
	return &Service{
		s1:          opts.S1,
		s2:          opts.S2,
		s3:          opts.S3,
		rewards:     opts.Rewards,
		pub:         opts.Publisher,
		doc:         doc,
		state:       st,
		announce:    opts.Announce,
		announceCh:  opts.AnnounceChannel,
		alertsCh:    opts.AlertsChannel,
		communities: comms,
		log:         log,
		now:         nowFn,
	}, nil
}

// Enabled reports whether at least one Splatoon game endpoint is configured.
func (s *Service) Enabled() bool {
	return s != nil && (s.s1.Configured() || s.s2.Configured() || s.s3.Configured())
}

// Snapshot returns live Splatfest status across all configured games (or one when game != "").
func (s *Service) Snapshot(ctx context.Context, game string) (Snapshot, error) {
	game = strings.ToLower(strings.TrimSpace(game))
	if game != "" && game != "s1" && game != "s2" && game != "s3" {
		return Snapshot{}, fmt.Errorf("%w: unknown game %q (want s1, s2, or s3)", publisher.ErrBadAction, game)
	}
	now := s.now()
	out := Snapshot{
		CheckedAt:       now,
		CanGrantRewards: s.rewards != nil && s.rewards.Configured(),
		Games:           map[string]GameSnapshot{},
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	add := func(k string, fn func() GameSnapshot) {
		if game != "" && game != k {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			gs := fn()
			mu.Lock()
			out.Games[k] = gs
			mu.Unlock()
		}()
	}
	if s.s1 != nil && (game == "" || game == "s1") {
		add("s1", func() GameSnapshot { return s.s1.FetchStatus(ctx, now) })
	} else if game == "" || game == "s1" {
		add("s1", func() GameSnapshot { return NewS1Client("", "", "", "").FetchStatus(ctx, now) })
	}
	if s.s2 != nil && (game == "" || game == "s2") {
		add("s2", func() GameSnapshot { return s.s2.FetchStatus(ctx, now) })
	} else if game == "" || game == "s2" {
		add("s2", func() GameSnapshot { return NewS2Client("").FetchStatus(ctx, now) })
	}
	if s.s3 != nil && (game == "" || game == "s3") {
		add("s3", func() GameSnapshot { return s.s3.FetchStatus(ctx, now) })
	} else if game == "" || game == "s3" {
		add("s3", func() GameSnapshot { return NewS3Client("", "").FetchStatus(ctx, now) })
	}
	wg.Wait()
	for k := range out.Games {
		g := out.Games[k]
		sort.Slice(g.Fests, func(i, j int) bool { return g.Fests[i].ID > g.Fests[j].ID })
		out.Games[k] = g
	}
	return out, nil
}

// DryRun validates plan locally and against the target game's backend without publishing.
func (s *Service) DryRun(ctx context.Context, plan publisher.SplatfestPlan) (DryRunResult, error) {
	if err := plan.Validate(); err != nil {
		return DryRunResult{}, err
	}
	switch plan.Game {
	case "s1":
		if !s.s1.CanPublish() {
			return DryRunResult{}, publisher.ErrNotConfigured
		}
		return s.s1.DryRun(ctx, plan)
	case "s2":
		if !s.s2.CanPublish() {
			return DryRunResult{}, publisher.ErrNotConfigured
		}
		return s.s2.DryRun(ctx, plan)
	case "s3":
		if !s.s3.CanPublish() {
			return DryRunResult{}, publisher.ErrNotConfigured
		}
		return s.s3.DryRun(ctx, plan)
	default:
		return DryRunResult{}, fmt.Errorf("%w: unsupported game %q", publisher.ErrBadAction, plan.Game)
	}
}

// Publish implements publisher.SplatfestBackend, dispatching approved proposals to the target owner service.
func (s *Service) Publish(ctx context.Context, plan publisher.SplatfestPlan) (publisher.Result, error) {
	if err := plan.Validate(); err != nil {
		return publisher.Result{}, err
	}
	switch plan.Game {
	case "s1":
		return s.s1.Publish(ctx, plan)
	case "s2":
		return s.s2.Publish(ctx, plan)
	case "s3":
		return s.s3.Publish(ctx, plan)
	default:
		return publisher.Result{}, fmt.Errorf("%w: unsupported game %q", publisher.ErrBadAction, plan.Game)
	}
}

// CancelS3 removes a scheduled Splatoon 3 Splatfest and records an audit entry when publisher is attached.
func (s *Service) CancelS3(ctx context.Context, actor, id string) error {
	if !s.s3.CanPublish() {
		return publisher.ErrNotConfigured
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: splatfest id is required", publisher.ErrBadAction)
	}
	err := s.s3.Cancel(ctx, id)
	if s.pub != nil {
		ev := "s3_cancelled"
		detail := "cancelled S3 fest " + id
		if err != nil {
			ev = "s3_cancel_failed"
			detail = err.Error()
		}
		_ = s.pub.Audit().Record(publisher.AuditEntry{
			Actor:    actor,
			Event:    ev,
			Tool:     publisher.ToolSplatfest,
			Category: publisher.CatSplatfest,
			EventID:  "splatfest:cancel:s3:" + id,
			Detail:   detail,
		})
	}
	return err
}

type phaseEvent struct {
	key        string
	game       string
	gameLabel  string
	template   string
	facts      publisher.Facts
	discordMsg string
	staffOnly  bool
}

func realTeamListText(teams []TeamStatus) string {
	var names []string
	for _, t := range teams {
		if name := strings.TrimSpace(t.Name); !isPlaceholderTeam(name) {
			names = append(names, name)
		}
	}
	return strings.Join(names, " vs ")
}

func friendlyS3EventTitle(f FestStatus, teamsText string) string {
	if teamsText != "" {
		return teamsText
	}
	title := strings.TrimSpace(f.Title)
	if title == "" || title == strings.TrimSpace(f.ID) {
		return "Splatoon 3 Splatfest"
	}
	// Reject titles composed solely of placeholder team IDs.
	parts := strings.Split(title, " vs ")
	allPlaceholder := len(parts) > 0
	for _, p := range parts {
		if !isPlaceholderTeam(p) {
			allPlaceholder = false
			break
		}
	}
	if allPlaceholder {
		return "Splatoon 3 Splatfest"
	}
	return title
}

func fmtShortTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func collectTwoTeamPhaseEvents(events []phaseEvent, g GameSnapshot, gameCode, openVerseGame, label string, now time.Time) []phaseEvent {
	if !g.Reachable {
		return events
	}
	for _, f := range g.Fests {
		teamsText := realTeamListText(f.Teams)
		eventTitle := strings.TrimSpace(f.Title)
		if eventTitle == "" || eventTitle == strings.TrimSpace(f.ID) || strings.HasPrefix(eventTitle, "Splatfest #") {
			if teamsText != "" {
				eventTitle = teamsText
			} else {
				eventTitle = openVerseGame + " Splatfest"
			}
		}
		hasScore := f.TotalMatches > 0
		for _, t := range f.Teams {
			if t.Score > 0 {
				hasScore = true
				break
			}
		}
		switch {
		case f.Result != nil && !now.Before(*f.Result):
			key := gameCode + ":" + f.ID + ":result"
			if !hasScore || f.LeaderIndex == nil || f.LeaderName == "" {
				events = append(events, phaseEvent{
					key:        key,
					game:       gameCode,
					staffOnly:  true,
					discordMsg: fmt.Sprintf("[%s - splatfest] Splatfest #%s (%s) ended with no recorded leader/matches; skipping public result post.", label, f.ID, eventTitle),
				})
				continue
			}
			leader := f.Teams[*f.LeaderIndex]
			score := ""
			if leader.WinPercent > 0 {
				score = fmt.Sprintf("%.1f%%", leader.WinPercent)
			} else if leader.Score > 0 {
				score = fmt.Sprintf("%d pts", leader.Score)
			}
			facts := publisher.Facts{
				"game":   openVerseGame,
				"event":  eventTitle,
				"winner": leader.Name,
				"score":  score,
			}
			msg := fmt.Sprintf("**%s Splatfest results:** %s won the %s Splatfest!", label, leader.Name, eventTitle)
			if score != "" {
				msg += fmt.Sprintf(" Final score: %s.", score)
			}
			events = append(events, phaseEvent{
				key: key, game: gameCode, gameLabel: openVerseGame, template: "result", facts: facts, discordMsg: msg,
			})
		case f.Start != nil && !now.Before(*f.Start) && (f.End == nil || now.Before(*f.End)):
			if teamsText == "" {
				continue
			}
			facts := publisher.Facts{
				"game":  openVerseGame,
				"event": eventTitle,
				"teams": teamsText,
				"end":   fmtShortTime(f.End),
			}
			msg := fmt.Sprintf("**%s Splatfest live now:** %s!", label, teamsText)
			if endStr := fmtShortTime(f.End); endStr != "" {
				msg += " Ends " + endStr + "."
			}
			events = append(events, phaseEvent{
				key: gameCode + ":" + f.ID + ":started", game: gameCode, gameLabel: openVerseGame, template: "started", facts: facts, discordMsg: msg,
			})
		case f.Phase == "announced" && f.Start != nil && now.Before(*f.Start):
			if teamsText == "" {
				continue
			}
			startStr := fmtShortTime(f.Start)
			facts := publisher.Facts{
				"game":  openVerseGame,
				"event": eventTitle,
				"teams": teamsText,
				"start": startStr,
				"end":   fmtShortTime(f.End),
			}
			msg := fmt.Sprintf("**%s Splatfest announced:** %s! Starts %s.", label, teamsText, startStr)
			events = append(events, phaseEvent{
				key: gameCode + ":" + f.ID + ":announced", game: gameCode, gameLabel: openVerseGame, template: "announced", facts: facts, discordMsg: msg,
			})
		}
	}
	return events
}

func (s *Service) collectEvents(snap Snapshot, now time.Time) []phaseEvent {
	var events []phaseEvent

	if g1, ok := snap.Games["s1"]; ok {
		events = collectTwoTeamPhaseEvents(events, g1, "s1", "Splatoon", "Splatoon (Wii U)", now)
	}
	if g2, ok := snap.Games["s2"]; ok {
		events = collectTwoTeamPhaseEvents(events, g2, "s2", "Splatoon 2", "Splatoon 2", now)
	}

	if g3, ok := snap.Games["s3"]; ok && g3.Reachable {
		for _, f := range g3.Fests {
			teamsText := realTeamListText(f.Teams)
			eventTitle := friendlyS3EventTitle(f, teamsText)
			switch f.Phase {
			case "announced":
				if f.Start == nil {
					continue
				}
				startStr := fmtShortTime(f.Start)
				facts := publisher.Facts{
					"game": "Splatoon 3", "event": eventTitle,
					"start": startStr, "end": fmtShortTime(f.End),
				}
				if teamsText != "" {
					facts["teams"] = teamsText
				}
				discordMsg := fmt.Sprintf("**Splatoon 3 Splatfest announced!** Starts %s.", startStr)
				if teamsText != "" {
					discordMsg = fmt.Sprintf("**Splatoon 3 Splatfest announced:** %s! Starts %s.", teamsText, startStr)
				}
				events = append(events, phaseEvent{
					key:        "s3:" + f.ID + ":announced",
					game:       "s3",
					gameLabel:  "Splatoon 3",
					template:   "announced",
					facts:      facts,
					discordMsg: discordMsg,
				})
			case "live":
				facts := publisher.Facts{
					"game": "Splatoon 3", "event": eventTitle, "end": fmtShortTime(f.End),
				}
				if teamsText != "" {
					facts["teams"] = teamsText
				}
				msg := "**Splatoon 3 Splatfest is live now!**"
				if teamsText != "" {
					msg = fmt.Sprintf("**Splatoon 3 Splatfest live now:** %s!", teamsText)
				}
				if endStr := fmtShortTime(f.End); endStr != "" {
					msg += " Ends " + endStr + "."
				}
				events = append(events, phaseEvent{
					key:        "s3:" + f.ID + ":started",
					game:       "s3",
					gameLabel:  "Splatoon 3",
					template:   "started",
					facts:      facts,
					discordMsg: msg,
				})
			case "halftime":
				// Only announce halftime when a real (non-placeholder) leader tally exists.
				if f.LeaderName == "" || isPlaceholderTeam(f.LeaderName) {
					continue
				}
				discordMsg := fmt.Sprintf("**Splatoon 3 Splatfest halftime:** %s leads!", f.LeaderName)
				if eventTitle != "" && eventTitle != "Splatoon 3 Splatfest" {
					discordMsg = fmt.Sprintf("**Splatoon 3 Splatfest halftime (%s):** %s leads!", eventTitle, f.LeaderName)
				}
				events = append(events, phaseEvent{
					key:        "s3:" + f.ID + ":halftime",
					game:       "s3",
					gameLabel:  "Splatoon 3",
					template:   "halftime",
					facts:      publisher.Facts{"game": "Splatoon 3", "event": eventTitle, "leader": f.LeaderName},
					discordMsg: discordMsg,
				})
			}
		}
	}

	return events
}

// PollOnce checks S1 and S3 state, baselines silently on first start, and posts
// unseen lifecycle events idempotently to OpenVerse and Discord.
func (s *Service) PollOnce(ctx context.Context, now time.Time) (PollSummary, error) {
	if now.IsZero() {
		now = s.now()
	}
	snap, err := s.Snapshot(ctx, "")
	if err != nil {
		return PollSummary{CheckedAt: now}, err
	}
	events := s.collectEvents(snap, now)

	s.mu.Lock()
	if !s.state.Baselined {
		for _, ev := range events {
			s.state.Notified[ev.key] = true
		}
		s.state.Baselined = true
		saveErr := s.doc.Save(s.state)
		s.mu.Unlock()
		if saveErr != nil {
			return PollSummary{CheckedAt: now, Baselined: true}, saveErr
		}
		s.log.Info("splatfest watch baselined", "keys", len(s.state.Notified))
		return PollSummary{CheckedAt: now, Baselined: true}, nil
	}
	var pending []phaseEvent
	for _, ev := range events {
		if !s.state.Notified[ev.key] {
			pending = append(pending, ev)
		}
	}
	s.mu.Unlock()

	summary := PollSummary{CheckedAt: now}
	for _, ev := range pending {
		if ev.staffOnly {
			if s.announce != nil && s.alertsCh != "" {
				if err := s.announce(s.alertsCh, ev.discordMsg); err != nil {
					summary.Errors = append(summary.Errors, err.Error())
					continue
				}
			}
			s.markNotified(ev.key)
			continue
		}

		if s.pub != nil && s.pub.Config().Enabled() {
			comm := s.pub.ResolveCommunity(ctx, publisher.CommunityRef{Name: s.communities[ev.game]}, "Announcements")
			act := publisher.Action{
				Tool:      publisher.ToolPost,
				Category:  publisher.CatSplatfest,
				Template:  ev.template,
				EventID:   "splatfest:" + ev.key,
				Community: comm,
				Facts:     ev.facts,
				Discuss:   true,
			}
			out, err := s.pub.Submit(ctx, publisher.System("splatfest"), act, false)
			if err != nil {
				summary.Errors = append(summary.Errors, ev.key+": "+err.Error())
				if errors.Is(err, publisher.ErrKilled) {
					break
				}
				continue
			}
			if out.Mode == "published" && out.Result != nil && out.Result.Status == "published" {
				summary.Posted++
			}
		}

		if s.announce != nil && s.announceCh != "" {
			if err := s.announce(s.announceCh, ev.discordMsg); err != nil {
				summary.Errors = append(summary.Errors, "discord "+ev.key+": "+err.Error())
			} else if s.pub == nil || !s.pub.Config().Enabled() {
				summary.Posted++
			}
		}
		s.markNotified(ev.key)
	}
	return summary, nil
}

func (s *Service) markNotified(key string) {
	s.mu.Lock()
	s.state.Notified[key] = true
	err := s.doc.Save(s.state)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("splatfest watch save failed", "key", key, "err", err)
	}
}

// Run polls Splatfest state until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	if every <= 0 || !s.Enabled() {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		if sum, err := s.PollOnce(c, s.now()); err != nil {
			s.log.Warn("splatfest poll failed", "err", err)
		} else if len(sum.Errors) > 0 {
			s.log.Warn("splatfest poll errors", "errors", sum.Errors)
		} else if sum.Posted > 0 {
			s.log.Info("splatfest lifecycle posted", "count", sum.Posted)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
