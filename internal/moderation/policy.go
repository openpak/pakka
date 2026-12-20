package moderation

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"pakka/internal/store"
)

// Delivery applies Discord moderation actions for confirmed policy cases.
// Non-piracy/non-bot-spam kicks and bans stay staff-only; piracy distribution,
// repeat piracy, and third-strike support-channel bot spam may auto-ban;
// confirmed piracy, bot_spam, or high-severity posts auto-delete.
type Delivery interface {
	Notice(Case, Notice) error
	Until(Case) (time.Time, error)
	SetUntil(Case, time.Time) error
	DeleteMessage(Case) error
	Ban(Case, string) error
	Unban(Case) error
	IsStaff(Case) bool
}

type Notice struct {
	Count                         int
	Expires                       time.Time
	Next                          time.Duration
	Review, Reversed              bool
	Deleted, Banned, RepeatPiracy bool
	BotSpam                       bool
	BotSpamOffence                int
}

type Policy struct {
	Start    time.Time
	Guild    string
	Store    *store.Store
	Delivery Delivery
	clock    func() time.Time
}

type strike struct {
	ID, Message, By, ReversedBy string
	Category                    string `json:"Category,omitempty"`
	Banned                      bool   `json:"Banned,omitempty"`
	At, Until                   time.Time
}
type record struct {
	LastIncident time.Time
	LastBotSpam  time.Time `json:"LastBotSpam,omitempty"`
	Events       []strike
	Pending      *strike
}

// Replay only actual sanctions. An appeal can reduce a penalty, never invent
// a timeout on a message for which no timeout was originally applied.
type counters struct {
	warnings, hours, days []time.Time
}

func active(times []time.Time, cut time.Time) []time.Time {
	for len(times) > 0 && !times[0].After(cut) {
		times = times[1:]
	}
	return times
}
func (s *counters) add(at time.Time, cap time.Duration) Notice {
	s.warnings = append(active(s.warnings, at.Add(-14*24*time.Hour)), at)
	s.hours = active(s.hours, at.Add(-30*24*time.Hour))
	s.days = active(s.days, at.Add(-90*24*time.Hour))
	n := Notice{Count: len(s.warnings), Expires: s.warnings[0].Add(14 * 24 * time.Hour)}
	if n.Count < 3 {
		return n
	}
	n.Count = 3
	n.Next = time.Hour
	if len(s.hours) >= 2 {
		n.Next = 24 * time.Hour
		n.Review = len(s.days) >= 2
	}
	if cap < n.Next {
		n.Next = cap
		n.Review = false
	}
	if n.Next == 0 {
		return n
	}
	s.warnings = nil
	if n.Next == time.Hour {
		s.hours = append(s.hours, at)
		return n
	}
	s.hours = nil
	if n.Review {
		s.days = nil
	} else {
		s.days = append(s.days, at)
	}
	return n
}
func botSpamDuration(priorCount int) (time.Duration, bool) {
	switch priorCount {
	case 0:
		return 24 * time.Hour, false
	case 1:
		return 7 * 24 * time.Hour, false
	default:
		return 0, true
	}
}

func (r *record) replay() (counters, time.Time) {
	var s counters
	var botSpam []time.Time
	var until time.Time
	for _, e := range r.Events {
		if e.ReversedBy != "" || e.Banned {
			continue
		}
		if e.Category == "bot_spam" {
			if e.Until.IsZero() {
				continue
			}
			botSpam = active(botSpam, e.At.Add(-90*24*time.Hour))
			want, shouldBan := botSpamDuration(len(botSpam))
			if shouldBan {
				want = 7 * 24 * time.Hour
			}
			applied := e.Until.Sub(e.At)
			if applied < want {
				want = applied
			}
			if want > 0 {
				if end := e.At.Add(want); end.After(until) {
					until = end
				}
				botSpam = append(botSpam, e.At)
			}
			continue
		}
		d := time.Duration(0)
		if !e.Until.IsZero() {
			d = e.Until.Sub(e.At)
		}
		n := s.add(e.At, d)
		if n.Next > 0 {
			if end := e.At.Add(n.Next); end.After(until) {
				until = end
			}
		}
	}
	return s, until
}

func (r *record) activeBotSpamCount(at time.Time) int {
	cut := at.Add(-90 * 24 * time.Hour)
	count := 0
	for _, e := range r.Events {
		if e.ReversedBy == "" && !e.Banned && e.Category == "bot_spam" && !e.Until.IsZero() && e.At.After(cut) {
			count++
		}
	}
	return count
}

func (r *record) lastActiveBotSpamEvent() *strike {
	for i := len(r.Events) - 1; i >= 0; i-- {
		if r.Events[i].Category == "bot_spam" && r.Events[i].ReversedBy == "" {
			return &r.Events[i]
		}
	}
	return nil
}

func (r *record) hasActivePiracyStrike(at time.Time) bool {
	cut := at.Add(-90 * 24 * time.Hour)
	for _, e := range r.Events {
		if e.ReversedBy == "" && !e.Banned && e.Category == "piracy" && e.At.After(cut) {
			return true
		}
	}
	return false
}

func isPiracyDistribution(c Case) bool {
	return c.Confirmed && c.Category == "piracy" && (c.Severity == SeverityHigh || c.SuggestedAction == SuggestBan)
}

func isBotSpam(c Case) bool {
	return c.Confirmed && c.Category == "bot_spam"
}

func shouldAutoDelete(c Case) bool {
	return c.Confirmed && (c.Category == "piracy" || c.Category == "bot_spam" || c.Severity == SeverityHigh)
}

func autoWarn(c Case) bool {
	if !c.Confirmed || (c.Severity != SeverityLow && c.Severity != SeverityMedium) {
		return false
	}
	if c.Category == "piracy" {
		return !isPiracyDistribution(c) && (c.SuggestedAction == SuggestWarn || c.SuggestedAction == SuggestSilence)
	}
	if c.SuggestedAction != SuggestWarn {
		return false
	}
	switch c.Category {
	case "harassment", "spam", "nsfw", "cheating", "other":
		return true
	}
	return false
}

func joinNotes(parts ...string) string {
	var out []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

func (p *Policy) eligible(c Case) bool {
	return p != nil && !p.Start.IsZero() && p.Guild != "" && c.Source == "discord" && c.GuildID == p.Guild && c.AuthorID != "" && c.MessageID != "" && !c.SentAt.Before(p.Start)
}

func (p *Policy) load(c Case) (store.Doc, record, error) {
	var r record
	if !p.eligible(c) || !p.Store.Durable() || p.Delivery == nil {
		return store.Doc{}, r, errors.New("policy unavailable for this message")
	}
	d := p.Store.Doc("chat-strikes-" + c.GuildID + "-" + c.AuthorID)
	err := d.Load(&r)
	return d, r, err
}

// Service serializes decisions on the single gateway. Persist intent before
// contacting Discord. An ambiguous delivery must be reconciled by staff,
// never retried as a fresh strike.
func (p *Policy) warn(c *Case, by string, now time.Time) error {
	d, r, err := p.load(*c)
	if err != nil {
		return err
	}
	if r.Pending != nil {
		return reviewError("check unfinished delivery for " + r.Pending.ID + " before retrying")
	}
	for _, e := range r.Events {
		if e.Message == c.MessageID {
			return reviewError("already processed as " + e.ID)
		}
	}
	previous := r.LastIncident
	grouped := c.SentAt.Before(r.LastIncident.Add(5 * time.Minute))
	if c.SentAt.After(r.LastIncident) {
		r.LastIncident = c.SentAt
	}
	s, until := r.replay()
	if len(r.Events) > 0 {
		prev := r.Events[len(r.Events)-1]
		grouped = grouped || !c.SentAt.After(prev.At) || c.SentAt.Before(until)
	}
	if grouped {
		if err := d.Save(r); err != nil {
			return err
		}
		return reviewError("same incident or during restriction, no additional strike")
	}

	n := s.add(now, 24*time.Hour)
	n.Deleted = c.Deleted
	current, err := p.Delivery.Until(*c)
	if err != nil || current.After(now) {
		return reviewError("check member timeout before warning")
	}
	e := strike{ID: c.ID, Message: c.MessageID, Category: c.Category, By: by, At: now}
	r.Pending = &e
	if err := d.Save(r); err != nil {
		return err
	}
	if err := p.Delivery.Notice(*c, n); err != nil {
		r.Pending = nil
		r.LastIncident = previous
		// Leave the same incident eligible for an explicit moderator retry.
		if err := d.Save(r); err != nil {
			return err
		}
		return reviewError("private delivery failed, no strike. Check DMs and retry Warn")
	}
	e.At = p.now().Truncate(time.Millisecond)
	if n.Next > 0 {
		e.Until = e.At.Add(n.Next)
	}
	if err := d.Save(r); err != nil {
		return err
	}
	var timeoutFailed bool
	if n.Next > 0 && p.Delivery.SetUntil(*c, e.Until) != nil {
		got, check := p.Delivery.Until(*c)
		if check != nil {
			return reviewError("timeout outcome unknown, check Discord")
		}
		if !got.Equal(e.Until) {
			timeoutFailed = true
			e.Until = time.Time{}
		}
	}
	r.Events = append(r.Events, e)
	r.Pending = nil
	if err := d.Save(r); err != nil {
		return err
	}
	c.Strike = true
	c.ResolutionNote = fmt.Sprintf("Private warning %d/3", n.Count)
	if timeoutFailed {
		c.ResolutionNote += ". Timeout failed, staff review required"
		return nil
	}
	if n.Next > 0 {
		c.ResolutionNote += fmt.Sprintf(" · timeout until <t:%d:F>", e.Until.Unix())
	}
	if n.Review {
		c.ResolutionNote += " · URGENT third 24h timeout. Review for kick or ban"
		return nil
	}
	c.Status = StatusWarned
	c.ResolvedAt = &e.At
	c.ResolvedBy = by
	return nil
}

type banKind int

const (
	banPiracyDistribution banKind = iota
	banRepeatPiracy
	banRepeatBotSpam
)

func (p *Policy) ban(c *Case, by string, now time.Time, kind banKind) error {
	d, r, err := p.load(*c)
	if err != nil {
		return err
	}
	if r.Pending != nil {
		return reviewError("check unfinished delivery for " + r.Pending.ID + " before retrying")
	}
	for _, e := range r.Events {
		if e.Message == c.MessageID {
			return reviewError("already processed as " + e.ID)
		}
	}
	e := strike{ID: c.ID, Message: c.MessageID, Category: c.Category, Banned: true, By: by, At: now}
	r.Pending = &e
	if err := d.Save(r); err != nil {
		return err
	}
	// Deliver notice before banning because Discord blocks DMs once no mutual guild remains.
	notice := Notice{Banned: true, Deleted: c.Deleted}
	var auditReason, label string
	switch kind {
	case banRepeatPiracy:
		notice.RepeatPiracy = true
		auditReason = fmt.Sprintf("Pakka mod %s: repeat piracy", c.ID)
		label = "Repeat piracy"
	case banRepeatBotSpam:
		notice.BotSpam = true
		notice.BotSpamOffence = 3
		auditReason = fmt.Sprintf("Pakka mod %s: repeat bot spam", c.ID)
		label = "Repeat bot spam"
	default:
		auditReason = fmt.Sprintf("Pakka mod %s: piracy distribution", c.ID)
		label = "Piracy distribution"
	}
	dmFailed := p.Delivery.Notice(*c, notice) != nil
	if err := p.Delivery.Ban(*c, auditReason); err != nil {
		r.Pending = nil
		if saveErr := d.Save(r); saveErr != nil {
			return saveErr
		}
		return reviewError("auto-ban failed, check Discord permissions and review")
	}
	e.At = p.now().Truncate(time.Millisecond)
	if kind == banRepeatBotSpam {
		if c.SentAt.After(r.LastBotSpam) {
			r.LastBotSpam = c.SentAt
		}
	} else if c.SentAt.After(r.LastIncident) {
		r.LastIncident = c.SentAt
	}
	r.Events = append(r.Events, e)
	r.Pending = nil
	if err := d.Save(r); err != nil {
		return err
	}
	c.Strike = true
	c.Status = StatusBanned
	c.ResolvedBy = by
	c.ResolvedAt = &e.At
	c.ResolutionNote = label + " auto-ban"
	if c.Deleted {
		c.ResolutionNote += " (message deleted)"
	}
	if dmFailed {
		c.ResolutionNote += ". DM failed"
	}
	return nil
}

func (p *Policy) timeoutBotSpam(c *Case, by string, now time.Time, dur time.Duration, offence int) error {
	d, r, err := p.load(*c)
	if err != nil {
		return err
	}
	if r.Pending != nil {
		return reviewError("check unfinished delivery for " + r.Pending.ID + " before retrying")
	}
	for _, e := range r.Events {
		if e.Message == c.MessageID {
			return reviewError("already processed as " + e.ID)
		}
	}
	current, err := p.Delivery.Until(*c)
	if err != nil || current.After(now) {
		return reviewError("check member timeout before applying bot-spam timeout")
	}
	e := strike{ID: c.ID, Message: c.MessageID, Category: "bot_spam", By: by, At: now}
	r.Pending = &e
	if err := d.Save(r); err != nil {
		return err
	}
	dmFailed := p.Delivery.Notice(*c, Notice{
		BotSpam:        true,
		BotSpamOffence: offence,
		Next:           dur,
		Deleted:        c.Deleted,
	}) != nil
	e.At = p.now().Truncate(time.Millisecond)
	e.Until = e.At.Add(dur)
	if err := d.Save(r); err != nil {
		return err
	}
	var timeoutFailed bool
	if p.Delivery.SetUntil(*c, e.Until) != nil {
		got, check := p.Delivery.Until(*c)
		if check != nil {
			return reviewError("timeout outcome unknown, check Discord")
		}
		if !got.Equal(e.Until) {
			timeoutFailed = true
			e.Until = time.Time{}
		}
	}
	if c.SentAt.After(r.LastBotSpam) {
		r.LastBotSpam = c.SentAt
	}
	r.Events = append(r.Events, e)
	r.Pending = nil
	if err := d.Save(r); err != nil {
		return err
	}
	c.Strike = true
	durLabel := "1-day"
	if dur >= 7*24*time.Hour {
		durLabel = "7-day"
	}
	c.ResolutionNote = fmt.Sprintf("Bot spam %s timeout (offence %d/3)", durLabel, offence)
	if timeoutFailed {
		c.ResolutionNote += ". Timeout failed, staff review required"
		if dmFailed {
			c.ResolutionNote += ". DM failed"
		}
		return nil
	}
	c.ResolutionNote += fmt.Sprintf(" · timeout until <t:%d:F>", e.Until.Unix())
	if c.Deleted {
		c.ResolutionNote += " (message deleted)"
	}
	if dmFailed {
		c.ResolutionNote += ". DM failed"
	}
	c.Status = StatusSilenced
	c.ResolvedAt = &e.At
	c.ResolvedBy = by
	return nil
}

func (p *Policy) enforceAuto(c *Case, now time.Time) {
	if p == nil || p.Delivery == nil {
		return
	}
	if p.Delivery.IsStaff(*c) {
		c.PolicyNote = "Staff author: automatic action skipped."
		return
	}
	var deleteNote string
	if shouldAutoDelete(*c) {
		if err := p.Delivery.DeleteMessage(*c); err != nil {
			deleteNote = "Auto-delete failed (check Manage Messages permission)."
		} else {
			c.Deleted = true
			deleteNote = "Message deleted."
		}
	}
	switch {
	case isPiracyDistribution(*c):
		if err := p.ban(c, "Pakka", now, banPiracyDistribution); err != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
		} else {
			c.PolicyNote = deleteNote
		}
	case isBotSpam(*c):
		d, r, err := p.load(*c)
		if err != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
			return
		}
		if r.Pending != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. check unfinished delivery for "+r.Pending.ID+" before retrying")
			return
		}
		for _, e := range r.Events {
			if e.Message == c.MessageID {
				c.PolicyNote = joinNotes(deleteNote, "Review required. already processed as "+e.ID)
				return
			}
		}
		grouped := !r.LastBotSpam.IsZero() && c.SentAt.Before(r.LastBotSpam.Add(5*time.Minute))
		_, until := r.replay()
		if prev := r.lastActiveBotSpamEvent(); prev != nil {
			grouped = grouped || !c.SentAt.After(prev.At)
		}
		grouped = grouped || c.SentAt.Before(until)
		if grouped {
			if c.SentAt.After(r.LastBotSpam) {
				r.LastBotSpam = c.SentAt
				_ = d.Save(r)
			}
			c.PolicyNote = joinNotes(deleteNote, "Same incident or during restriction, no additional bot-spam penalty.")
			return
		}
		prior := r.activeBotSpamCount(now)
		dur, shouldBan := botSpamDuration(prior)
		if shouldBan {
			if err := p.ban(c, "Pakka", now, banRepeatBotSpam); err != nil {
				c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
			} else {
				c.PolicyNote = deleteNote
			}
			return
		}
		if err := p.timeoutBotSpam(c, "Pakka", now, dur, prior+1); err != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
		} else {
			c.PolicyNote = deleteNote
		}
	case c.Category == "piracy" && c.Confirmed:
		d, r, err := p.load(*c)
		if err != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
			return
		}
		if r.Pending != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. check unfinished delivery for "+r.Pending.ID+" before retrying")
			return
		}
		for _, e := range r.Events {
			if e.Message == c.MessageID {
				c.PolicyNote = joinNotes(deleteNote, "Review required. already processed as "+e.ID)
				return
			}
		}
		grouped := c.SentAt.Before(r.LastIncident.Add(5 * time.Minute))
		_, until := r.replay()
		if len(r.Events) > 0 {
			prev := r.Events[len(r.Events)-1]
			grouped = grouped || !c.SentAt.After(prev.At) || c.SentAt.Before(until)
		}
		if !grouped && r.hasActivePiracyStrike(now) {
			if err := p.ban(c, "Pakka", now, banRepeatPiracy); err != nil {
				c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
			} else {
				c.PolicyNote = deleteNote
			}
			return
		}
		_ = d
		if autoWarn(*c) {
			if err := p.warn(c, "Pakka", now); err != nil {
				c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
			} else {
				c.PolicyNote = deleteNote
			}
			return
		}
		c.PolicyNote = joinNotes(deleteNote, "Staff review required.")
	case autoWarn(*c):
		if err := p.warn(c, "Pakka", now); err != nil {
			c.PolicyNote = joinNotes(deleteNote, "Review required. "+policyMessage(err))
		} else {
			c.PolicyNote = deleteNote
		}
	default:
		if deleteNote != "" {
			c.PolicyNote = joinNotes(deleteNote, "Staff review required.")
		}
	}
}

func (p *Policy) reverse(c *Case, by string) error {
	d, r, err := p.load(*c)
	if err != nil {
		return err
	}
	if r.Pending != nil {
		return reviewError("check unfinished delivery first")
	}
	_, old := r.replay()
	found := false
	wasBan := false
	wasBotSpam := false
	for i, e := range r.Events {
		if e.ID == c.ID && e.ReversedBy == "" {
			if e.By == by {
				return reviewError("a different moderator must review the appeal")
			}
			r.Events[i].ReversedBy = by
			found = true
			wasBan = e.Banned
			wasBotSpam = e.Category == "bot_spam"
		}
	}
	if !found {
		return reviewError("no active decision found")
	}
	if wasBan {
		if err := p.Delivery.Unban(*c); err != nil {
			return err
		}
		if err := d.Save(r); err != nil {
			return err
		}
		now := p.now()
		c.Status = StatusReversed
		c.ResolvedAt = &now
		c.ResolvedBy = by
		c.ResolutionNote = "Auto-ban reversed and user unbanned."
		if p.Delivery.Notice(*c, Notice{Reversed: true, Banned: true, BotSpam: wasBotSpam}) != nil {
			c.ResolutionNote += " DM failed, contact player via appeal."
		}
		return nil
	}
	_, next := r.replay()
	now := p.now()
	if next.Before(old) && old.After(now) {
		current, err := p.Delivery.Until(*c)
		if err != nil {
			return err
		}
		if current.Equal(old) {
			if !next.After(now) {
				next = time.Time{}
			}
			if err := p.Delivery.SetUntil(*c, next); err != nil {
				return err
			}
		}
	}
	if err := d.Save(r); err != nil {
		return err
	}
	c.Status = StatusReversed
	c.ResolvedAt = &now
	c.ResolvedBy = by
	if wasBotSpam {
		c.ResolutionNote = "Bot-spam timeout reversed."
	} else {
		c.ResolutionNote = "Warning reversed. Review any dependent kick or ban."
	}
	if p.Delivery.Notice(*c, Notice{Reversed: true, BotSpam: wasBotSpam}) != nil {
		c.ResolutionNote += " DM failed, contact player via appeal."
	}
	return nil
}

func (p *Policy) now() time.Time {
	if p.clock != nil {
		return p.clock()
	}
	return time.Now().UTC()
}

type reviewError string

func (e reviewError) Error() string { return string(e) }
func policyMessage(err error) string {
	var e reviewError
	if errors.As(err, &e) {
		return e.Error()
	}
	return "Check storage and Discord delivery before retrying."
}

// Review applies a moderator decision to the same ledger as automatic notices.
func (s *Service) Review(id, action, by string) (Case, error) {
	s.decisions.Lock()
	defer s.decisions.Unlock()
	c, ok := s.Get(id)
	if !ok {
		return c, ErrNotFound
	}
	var err error
	switch action {
	case "warn":
		if c.Status != StatusOpen || c.Strike || !s.policy.eligible(c) {
			return c, ErrAlreadyResolved
		}
		err = s.policy.warn(&c, by, s.policy.now())
	case "reverse":
		if !c.Strike || c.Status == StatusReversed {
			return c, ErrNotFound
		}
		err = s.policy.reverse(&c, by)
	case "approve":
		if c.Status != StatusOpen || c.FirstApprover != "" {
			return c, ErrAlreadyResolved
		}
		c.FirstApprover = by
	default:
		return c, ErrNotFound
	}
	if err != nil {
		return c, errors.New(policyMessage(err))
	}
	c.PolicyNote = ""
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ok := s.byID[id]
	if !ok {
		return c, ErrNotFound
	}
	c.ReviewChannelID = s.cases[idx].ReviewChannelID
	c.ReviewMessageID = s.cases[idx].ReviewMessageID
	s.cases[idx] = c
	s.saveLocked()
	return c, nil
}
