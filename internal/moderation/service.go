package moderation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"pakka/internal/store"
)

const (
	defaultHistoryPerRoom = 12
	defaultMaxCases       = 200
	defaultCooldown       = 5 * time.Minute
	defaultQueueSize      = 128
	defaultWorkers        = 2
	minMessageChars       = 3
)

// ErrNotFound is returned when a case ID does not exist.
var ErrNotFound = errors.New("moderation case not found")

// ErrAlreadyResolved is returned when a case was already resolved.
var ErrAlreadyResolved = errors.New("moderation case already resolved")

// Options configures the moderation Service.
type Options struct {
	Policy *Policy
	// Screener is the fast monitoring model (required to screen messages).
	Screener Screener
	// Decider is an optional stronger decision model for second-pass review.
	Decider Decider
	// FetchContext optionally retrieves wider surrounding conversation context
	// (before, replied-to, and after) before invoking Decider.
	FetchContext ContextFetcher
	// SelfHarmContextDelay waits after msg.Timestamp before fetching context
	// when the screener flags self_harm so immediate follow-up banter arrives.
	SelfHarmContextDelay time.Duration
	// Store persists cases durably when non-nil and durable.
	Store *store.Store
	// OnFlag is called whenever a confirmed case is created (e.g. posts the
	// review card to Discord and returns the review channel/message IDs).
	OnFlag func(c Case) (reviewChannelID, reviewMessageID string, err error)
	// Redact strips infrastructure/secrets from excerpts before storing or posting.
	Redact func(string) string
	// Cooldown suppresses repeat flags for the same (source, room, author).
	Cooldown time.Duration
	// MinSeverity filters out flags below this level (default SeverityLow).
	MinSeverity Severity
	// Log receives structured operational logs.
	Log *slog.Logger
}

// Service buffers chat conversations, screens messages asynchronously, and
// tracks moderation cases for human review.
type Service struct {
	pending              map[*screening]bool
	policy               *Policy
	decisions            sync.Mutex
	screener             Screener
	decider              Decider
	fetchContext         ContextFetcher
	selfHarmContextDelay time.Duration
	onFlag               func(Case) (string, string, error)
	redact               func(string) string
	cooldown             time.Duration
	minSeverity          Severity
	log                  *slog.Logger

	mu      sync.Mutex
	doc     store.Doc
	durable bool
	history map[string][]Message // source/room -> rolling window
	last    map[string]time.Time // source/room/author -> last flag
	cases   []Case
	byID    map[string]int

	queue chan Message
	wg    sync.WaitGroup
}

// New builds the moderation Service and loads any stored cases.
func New(opts Options) *Service {
	if opts.Cooldown <= 0 {
		opts.Cooldown = defaultCooldown
	}
	if opts.MinSeverity == "" || opts.MinSeverity == SeverityNone {
		opts.MinSeverity = SeverityLow
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	s := &Service{
		policy:               opts.Policy,
		screener:             opts.Screener,
		decider:              opts.Decider,
		fetchContext:         opts.FetchContext,
		selfHarmContextDelay: opts.SelfHarmContextDelay,
		onFlag:               opts.OnFlag,
		redact:               opts.Redact,
		cooldown:             opts.Cooldown,
		minSeverity:          opts.MinSeverity,
		log:                  opts.Log,
		history:              map[string][]Message{},
		last:                 map[string]time.Time{},
		byID:                 map[string]int{},
		queue:                make(chan Message, defaultQueueSize),
	}
	if opts.Store.Durable() {
		s.doc, s.durable = opts.Store.Doc("mod-cases"), true
		var saved []Case
		if err := s.doc.Load(&saved); err == nil && len(saved) > 0 {
			s.cases = saved
			s.rebuildIndexLocked()
		}
	}
	return s
}

// SetOnFlag attaches or replaces the flag notification callback.
func (s *Service) SetOnFlag(fn func(Case) (string, string, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onFlag = fn
}

// SetContextFetcher attaches or replaces the surrounding-context fetcher used
// during second-pass review.
func (s *Service) SetContextFetcher(fn ContextFetcher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchContext = fn
}

// Run starts background worker goroutines until ctx is canceled.
func (s *Service) Run(ctx context.Context) {
	for range defaultWorkers {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case msg := <-s.queue:
					s.Process(ctx, msg)
				}
			}
		}()
	}
	<-ctx.Done()
	s.wg.Wait()
}

type screening struct {
	account, room string
	cancel        context.CancelFunc
}

// ForgetPlayer clears transient player context. Retained review cases have
// their own lifecycle. An empty room selects every conversation for account.
func (s *Service) ForgetPlayer(account, room string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := range s.pending {
		if p.account == account && (room == "" || p.room == room) {
			if p.cancel != nil {
				p.cancel()
			}
			delete(s.pending, p)
		}
	}
	for key, h := range s.history {
		if strings.HasPrefix(key, "player-chat\x00") && len(h) > 0 && h[0].AuthorID == account && (room == "" || h[0].RoomID == room) {
			delete(s.history, key)
		}
	}
	for key := range s.last {
		if strings.HasPrefix(key, "player-chat\x00") && strings.HasSuffix(key, "\x00"+account) && (room == "" || key == "player-chat\x00"+room+"\x00"+account) {
			delete(s.last, key)
		}
	}
}

func (s *Service) release(p *screening) {
	s.mu.Lock()
	delete(s.pending, p)
	s.mu.Unlock()
}

// Submit enqueues a message for non-blocking moderation screening. Returns
// false if the service has no screener, the message is empty, or the queue is full.
func (s *Service) Submit(msg Message) bool {
	if s == nil || s.screener == nil {
		return false
	}
	msg.Content = strings.TrimSpace(msg.Content)
	if len(msg.Content) < minMessageChars && len(msg.Attachments) == 0 {
		return false
	}
	if msg.Timestamp.IsZero() {
		msg.Gateway = false
		msg.Timestamp = time.Now().UTC()
	}
	if msg.Source == "player-chat" {
		msg.pending = &screening{account: msg.AuthorID, room: msg.RoomID}
		s.mu.Lock()
		if s.pending == nil {
			s.pending = make(map[*screening]bool)
		}
		s.pending[msg.pending] = true
		s.mu.Unlock()
	}
	select {
	case s.queue <- msg:
		return true
	default:
		if msg.pending != nil {
			s.release(msg.pending)
		}
		s.log.Warn("moderation queue full, dropping message", "source", msg.Source, "room", msg.RoomID)
		return false
	}
}

// Process synchronously screens one message (used by workers and unit tests).
// Returns the created Case if flagged and confirmed, else nil.
func (s *Service) Process(ctx context.Context, msg Message) *Case {
	if s == nil || s.screener == nil {
		return nil
	}
	msg.Content = strings.TrimSpace(msg.Content)
	if len(msg.Content) < minMessageChars && len(msg.Attachments) == 0 {
		return nil
	}
	if msg.Timestamp.IsZero() {
		msg.Gateway = false
		msg.Timestamp = time.Now().UTC()
	}

	roomKey := msg.Source + "\x00" + msg.RoomID
	authorKey := roomKey + "\x00" + msg.AuthorID

	s.mu.Lock()
	p := msg.pending
	if p != nil {
		if !s.pending[p] {
			s.mu.Unlock()
			return nil
		}
		ctx, p.cancel = context.WithCancel(ctx)
		defer p.cancel()
		defer s.release(p)
		msg.pending = nil
	}
	recent := append([]Message(nil), s.history[roomKey]...)
	s.appendHistoryLocked(roomKey, msg)
	inCooldown := false
	if last, ok := s.last[authorKey]; ok && time.Since(last) < s.cooldown {
		inCooldown = true
	}
	s.mu.Unlock()

	live := msg.Gateway && s.policy != nil && !msg.Timestamp.Before(s.policy.Start) && msg.GuildID == s.policy.Guild
	if inCooldown && !live {
		return nil
	}

	screenCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	initial, err := s.screener.Screen(screenCtx, msg, recent)
	if err != nil {
		s.log.Warn("moderation screen failed", "source", msg.Source, "room", msg.RoomID, "err", err)
		return nil
	}
	initial = normalizeAssessment(initial)
	if !initial.Flag {
		return nil
	}

	final := initial
	confirmed := false
	decisionModel := ""
	if s.decider != nil {
		if initial.Category == "self_harm" && s.selfHarmContextDelay > 0 && !msg.Timestamp.IsZero() {
			remaining := s.selfHarmContextDelay - time.Since(msg.Timestamp)
			if remaining > s.selfHarmContextDelay {
				remaining = s.selfHarmContextDelay
			}
			if remaining > 0 {
				timer := time.NewTimer(remaining)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil
				case <-timer.C:
				}
			}
		}

		around := ContextWindow{Before: recent}
		s.mu.Lock()
		fetcher := s.fetchContext
		s.mu.Unlock()
		if fetcher != nil {
			fetchCtx, fetchCancel := context.WithTimeout(ctx, 10*time.Second)
			fetched, fetchErr := fetcher(fetchCtx, msg)
			fetchCancel()
			if fetchErr != nil {
				s.log.Warn("moderation context fetch failed, using rolling history",
					"source", msg.Source, "room", msg.RoomID, "category", initial.Category, "err", fetchErr)
			} else {
				if len(fetched.Before) > 0 {
					around.Before = fetched.Before
				}
				if len(fetched.After) > 0 {
					around.After = fetched.After
				}
				if fetched.RepliedTo != nil {
					around.RepliedTo = fetched.RepliedTo
				}
				s.log.Info("moderation context fetched",
					"source", msg.Source, "room", msg.RoomID, "category", initial.Category,
					"before", len(around.Before), "after", len(around.After), "has_reply", around.RepliedTo != nil)
			}
		}
		if len(around.After) == 0 {
			around.After = s.afterHistory(roomKey, msg)
		}

		decCtx, decCancel := context.WithTimeout(ctx, 60*time.Second)
		defer decCancel()
		var verdict Assessment
		var err error
		if cd, ok := s.decider.(ContextDecider); ok {
			verdict, err = cd.DecideWithContext(decCtx, msg, around, initial)
		} else {
			verdict, err = s.decider.Decide(decCtx, msg, around.Before, initial)
		}
		if err != nil {
			s.log.Warn("moderation decision model failed, falling back to screener flag",
				"source", msg.Source, "room", msg.RoomID, "err", err)
		} else {
			verdict = normalizeAssessment(verdict)
			if !verdict.Flag && (!live || initial.SuggestedAction != SuggestWarn || initial.Category == "piracy" || initial.Category == "self_harm" || initial.Category == "bot_spam") {
				s.log.Info("moderation flag cleared by decision model",
					"source", msg.Source, "room", msg.RoomID, "author", msg.AuthorID,
					"screener_category", initial.Category)
				return nil
			}
			if verdict.Flag {
				final = verdict
				confirmed = true
			}
			decisionModel = s.decider.ModelName()
		}
	}

	if severityRank(final.Severity) < severityRank(s.minSeverity) {
		return nil
	}

	rawExcerpt := msg.Content
	if len(msg.Attachments) > 0 {
		attLine := "[attachments: " + strings.Join(msg.Attachments, ", ") + "]"
		if rawExcerpt != "" {
			rawExcerpt += "\n" + attLine
		} else {
			rawExcerpt = attLine
		}
	}
	excerpt := clip(rawExcerpt, 300)
	if s.redact != nil {
		excerpt = s.redact(excerpt)
	}
	c := Case{
		ID:              newCaseID(),
		Status:          StatusOpen,
		CreatedAt:       time.Now().UTC(),
		Source:          msg.Source,
		GuildID:         msg.GuildID,
		RoomID:          msg.RoomID,
		RoomName:        msg.RoomName,
		MessageID:       msg.MessageID,
		AuthorID:        msg.AuthorID,
		AuthorName:      msg.AuthorName,
		Excerpt:         excerpt,
		Language:        final.Language,
		Severity:        final.Severity,
		Category:        final.Category,
		Reason:          final.Reason,
		SuggestedAction: final.SuggestedAction,
		MonitorModel:    s.screener.ModelName(),
		DecisionModel:   decisionModel,
		Confirmed:       confirmed,
	}

	if live {
		c.SentAt = msg.Timestamp
		if msg.ReviewOnly {
			c.PolicyNote = "Restricted channel: review only."
		} else if msg.AuthorStaff {
			if shouldAutoDelete(c) || autoWarn(c) || isBotSpam(c) {
				c.PolicyNote = "Staff author: automatic action skipped."
			}
		} else if s.policy.eligible(c) && (shouldAutoDelete(c) || autoWarn(c) || isBotSpam(c)) {
			s.decisions.Lock()
			s.policy.enforceAuto(&c, s.policy.now())
			s.decisions.Unlock()
		}
	}
	s.mu.Lock()
	if p != nil && !s.pending[p] {
		s.mu.Unlock()
		return nil
	}
	s.last[authorKey] = time.Now()
	if len(s.last) > 2000 {
		s.last = map[string]time.Time{authorKey: time.Now()}
	}
	s.cases = append(s.cases, c)
	if len(s.cases) > defaultMaxCases {
		keep := s.cases[:0]
		for i, old := range s.cases {
			if i >= len(s.cases)-defaultMaxCases || (!old.SentAt.IsZero() && (old.Status == StatusOpen || old.CreatedAt.After(c.CreatedAt.Add(-135*24*time.Hour)))) {
				keep = append(keep, old)
			}
		}
		s.cases = keep
	}
	s.rebuildIndexLocked()
	s.saveLocked()
	cb := s.onFlag
	s.mu.Unlock()

	if cb != nil {
		chID, msgID, err := cb(c)
		if err != nil {
			s.log.Warn("moderation flag notify failed", "case", c.ID, "err", err)
		} else if chID != "" || msgID != "" {
			s.AttachReviewMessage(c.ID, chID, msgID)
			c.ReviewChannelID = chID
			c.ReviewMessageID = msgID
		}
	}
	s.log.Info("moderation case flagged",
		"case", c.ID, "source", c.Source, "room", c.RoomID,
		"severity", c.Severity, "category", c.Category, "suggested", c.SuggestedAction,
		"confirmed", c.Confirmed)
	return &c
}

// AttachReviewMessage records the Discord review message coordinates for a case.
func (s *Service) AttachReviewMessage(id, channelID, messageID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.byID[id]
	if !ok {
		return
	}
	s.cases[idx].ReviewChannelID = channelID
	s.cases[idx].ReviewMessageID = messageID
	s.saveLocked()
}

// Get returns a copy of a case by ID.
func (s *Service) Get(id string) (Case, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.byID[id]
	if !ok {
		return Case{}, false
	}
	return s.cases[idx], true
}

// List returns cases newest first. If openOnly is true, only open cases are returned.
func (s *Service) List(openOnly bool, limit int) []Case {
	return s.ListForGuild("", openOnly, limit)
}

// ListForGuild filters before limiting, retaining external cases for staff.
func (s *Service) ListForGuild(guild string, openOnly bool, limit int) []Case {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 20
	}
	var out []Case
	for i := len(s.cases) - 1; i >= 0 && len(out) < limit; i-- {
		c := s.cases[i]
		if guild != "" && c.GuildID != "" && c.GuildID != guild {
			continue
		}
		if openOnly && c.Status != StatusOpen {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Resolve marks an open case resolved by a human moderator.
func (s *Service) Resolve(id string, status CaseStatus, moderatorID, note string) (Case, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.byID[id]
	if !ok {
		return Case{}, ErrNotFound
	}
	if s.cases[idx].Status != StatusOpen {
		return s.cases[idx], ErrAlreadyResolved
	}
	now := time.Now().UTC()
	s.cases[idx].Status = status
	s.cases[idx].ResolvedBy = moderatorID
	s.cases[idx].ResolvedAt = &now
	s.cases[idx].ResolutionNote = strings.TrimSpace(note)
	s.saveLocked()
	return s.cases[idx], nil
}

func (s *Service) appendHistoryLocked(roomKey string, msg Message) {
	if len(s.history) > 500 {
		s.history = map[string][]Message{}
	}
	h := append(s.history[roomKey], msg)
	if len(h) > defaultHistoryPerRoom {
		h = append([]Message(nil), h[len(h)-defaultHistoryPerRoom:]...)
	}
	s.history[roomKey] = h
}

func (s *Service) afterHistory(roomKey string, msg Message) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.history[roomKey]
	idx := -1
	for i := len(h) - 1; i >= 0; i-- {
		if msg.MessageID != "" {
			if h[i].MessageID == msg.MessageID {
				idx = i
				break
			}
			continue
		}
		if h[i].AuthorID == msg.AuthorID && h[i].Content == msg.Content && h[i].Timestamp.Equal(msg.Timestamp) {
			idx = i
			break
		}
	}
	if idx < 0 || idx+1 >= len(h) {
		return nil
	}
	return append([]Message(nil), h[idx+1:]...)
}

func (s *Service) rebuildIndexLocked() {
	s.byID = make(map[string]int, len(s.cases))
	for i, c := range s.cases {
		s.byID[c.ID] = i
	}
}

func (s *Service) saveLocked() {
	if s.durable {
		if err := s.doc.Save(s.cases); err != nil {
			s.log.Error("moderation case save failed", "err", err)
		}
	}
}

func severityRank(s Severity) int {
	switch s {
	case SeverityLow:
		return 1
	case SeverityMedium:
		return 2
	case SeverityHigh:
		return 3
	default:
		return 0
	}
}

func newCaseID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "mod-" + hex.EncodeToString(b[:])
}

func (s *Service) String() string {
	if s == nil || s.screener == nil {
		return "disabled"
	}
	if s.decider != nil {
		return fmt.Sprintf("screener=%s decider=%s", s.screener.ModelName(), s.decider.ModelName())
	}
	return fmt.Sprintf("screener=%s", s.screener.ModelName())
}
