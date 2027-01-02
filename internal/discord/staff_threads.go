package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"pakka/internal/privacy"
)

// StaffThread is a deliberately small projection. Raw reports, attachments,
// player chat histories and model internals are never exposed by this API.
type StaffThread struct {
	ID         string      `json:"id"`
	Source     string      `json:"source"`
	Subject    string      `json:"subject"`
	TicketID   int64       `json:"ticket_id,omitempty"`
	Updated    time.Time   `json:"updated"`
	ThreadID   string      `json:"thread_id,omitempty"`
	ThreadURL  string      `json:"thread_url,omitempty"`
	DeliveryID string      `json:"delivery_id,omitempty"`
	Messages   []StaffTurn `json:"messages,omitempty"`
}
type StaffTurn struct {
	At   time.Time `json:"at"`
	From string    `json:"from"`
	Text string    `json:"text"`
}
type conversation struct {
	StaffThread
	Owner string `json:"owner,omitempty"`
}
type StaffAccess struct {
	Actor                    string
	Tickets, Services, Admin bool
	Guild                    string
}

const staffDoc = "staff-conversations"

func StaffText(text string) string {
	return clipTriage(privacy.Sanitize(Redact(strings.TrimSpace(text))), 8000)
}
func (t *TriageMonitor) loadStaffThreads() {
	if t.store == nil {
		return
	}
	if err := t.store.Doc(staffDoc).Load(&t.conversations); err != nil {
		t.log.Error("staff conversations unavailable", "err", err)
		t.historyUnavailable = true
	}
}

func (t *TriageMonitor) saveTurns(c conversation, turns ...StaffTurn) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.historyUnavailable {
		return errors.New("staff history unavailable")
	}
	if t.conversations == nil {
		t.conversations = make(map[string]conversation)
	}
	if existing, ok := t.conversations[c.ID]; ok {
		c = existing
	}
	c.Updated = time.Now().UTC()
	for _, turn := range turns {
		turn.At = c.Updated
		turn.Text = StaffText(turn.Text)
		if turn.Text != "" {
			c.Messages = append(c.Messages, turn)
		}
	}
	if n := len(c.Messages); n > 80 {
		c.Messages = c.Messages[n-80:]
	}
	t.conversations[c.ID] = c
	if len(t.conversations) > 500 {
		oldest := c
		for _, row := range t.conversations {
			if row.Updated.Before(oldest.Updated) {
				oldest = row
			}
		}
		delete(t.conversations, oldest.ID)
	}
	if t.store != nil {
		return t.store.Doc(staffDoc).Save(t.conversations)
	}
	return nil
}

func (t *TriageMonitor) RecordDraft(id int64, subject, summary, text string) {
	c := conversation{StaffThread: StaffThread{ID: fmt.Sprintf("draft-%d", id), Source: "draft", TicketID: id, Subject: StaffText(subject)}}
	if err := t.saveTurns(c, StaffTurn{From: "Staff", Text: fmt.Sprintf("Draft requested for ticket #%d", id)}, StaffTurn{From: "Pakka", Text: summary}, StaffTurn{From: "Pakka", Text: text}); err != nil {
		t.log.Warn("draft history save failed", "err", err)
	}
}

func (t *TriageMonitor) RecordQuestion(actor, id, question, answer string) (string, error) {
	if id == "" {
		id = newPrefixedID("ask") + newPrefixedID("")
	} else {
		t.mu.Lock()
		c, ok := t.conversations[id]
		t.mu.Unlock()
		if !ok || c.Owner != actor || c.Source != "pakka" {
			return "", ErrTriageReportNotFound
		}
	}
	c := conversation{StaffThread: StaffThread{ID: id, Source: "pakka", Subject: clipTriage(StaffText(question), 100)}, Owner: actor}
	return id, t.saveTurns(c, StaffTurn{From: "Staff", Text: question}, StaffTurn{From: "Pakka", Text: answer})
}

func (t *TriageMonitor) StaffThreads(access StaffAccess, id string) ([]StaffThread, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.historyUnavailable {
		return nil, errors.New("staff history unavailable")
	}
	out := []StaffThread{}
	add := func(row StaffThread) {
		if id == "" {
			row.Messages = nil
		} else if row.ID != id {
			return
		}
		out = append(out, row)
	}
	for _, c := range t.conversations {
		if c.Source == "pakka" && c.Owner == access.Actor || c.Source == "draft" && access.Tickets {
			add(c.StaffThread)
		}
	}
	for _, r := range t.bugs {
		if r.Status != "opened" || (id != "" && r.ID != id) {
			continue
		}
		switch r.Source {
		case "ticket":
			if !access.Tickets {
				continue
			}
		case "activity":
			if !access.Services || r.StaffAdminOnly && !access.Admin {
				continue
			}
		case "discord":
			if !access.Admin || access.Guild == "" || r.GuildID != access.Guild {
				continue
			}
		case "fluxer":
			if !access.Admin {
				continue
			}
		default:
			continue
		}
		row := StaffThread{ID: r.ID, Subject: clipTriage(StaffText(reportSubject(r)), 180), Source: r.Source, TicketID: r.TicketID,
			Updated: r.ActedAt, ThreadID: r.T3ThreadID, ThreadURL: r.T3ThreadURL, DeliveryID: r.T3DeliveryID}
		if row.Updated.IsZero() {
			row.Updated = r.CreatedAt
		}
		if r.StaffSummary != "" && id != "" {
			row.Messages = []StaffTurn{{At: row.Updated, From: "Brief", Text: StaffText(r.StaffSummary)}}
		}
		if c, ok := t.conversations[r.ID]; ok {
			if c.Updated.After(row.Updated) {
				row.Updated = c.Updated
			}
			if id != "" {
				row.Messages = append(row.Messages, c.Messages...)
			}
		}
		add(row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out, nil
}

// Repeated clicks use the same delivery key. Persist the pending record before
// dispatch so a callback arriving before the webhook response can attach to it.
func (t *TriageMonitor) OpenActivity(ctx context.Context, id, subject, summary, actor string, adminOnly bool) error {
	t.mu.Lock()
	if r, ok := t.bugs[id]; ok && r.Status == "opened" {
		t.mu.Unlock()
		return nil
	}
	if t.inFlight[id] || t.t3 == nil {
		t.mu.Unlock()
		return errors.New("investigation pending or unavailable")
	}
	t.inFlight[id] = true
	rep := TriageBugReport{ID: id, Source: "activity", Subject: StaffText(subject), StaffSummary: StaffText(summary), Content: StaffText(summary), StaffAdminOnly: adminOnly, Status: "pending", CreatedAt: time.Now().UTC(), ActedBy: actor}
	t.bugs[id] = rep
	t.pruneBugsLocked()
	t.persistBugsLocked()
	t.mu.Unlock()
	res, err := t.openT3Thread(ctx, rep, actor)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.inFlight, id)
	rep = t.bugs[id]
	if err != nil && rep.T3ThreadID == "" && rep.T3ThreadURL == "" {
		return err
	}
	applyT3Result(&rep, res)
	rep.Status = "opened"
	rep.ActedAt = time.Now().UTC()
	t.bugs[id] = rep
	t.persistBugsLocked()
	return nil
}

func (d *fluxDesk) openStaffThread(ctx context.Context, r TriageBugReport, actor string) error {
	if d.triage == nil {
		return d.trigger.OpenThread(ctx, r, actor)
	}
	var result T3OpenResult
	var err error
	if rt, ok := d.trigger.(t3ResultTrigger); ok {
		result, err = rt.OpenThreadWithResult(ctx, r, actor)
	} else {
		err = d.trigger.OpenThread(ctx, r, actor)
	}
	if err != nil {
		return err
	}
	r.Status = "opened"
	r.ActedBy = actor
	r.ActedAt = time.Now().UTC()
	applyT3Result(&r, result)
	d.triage.saveBug(r)
	return nil
}
