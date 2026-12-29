package publisher

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"pakka/internal/store"
	"sort"
	"sync"
	"time"
)

// Queue errors.
var (
	ErrNoDraft     = errors.New("no such draft")
	ErrNotPending  = errors.New("draft is not waiting for a decision")
	ErrQueueFull   = errors.New("review queue is full")
	maxPendingSize = 200
)

// Queue is the review queue: proposals wait here until a staff member
// approves or rejects them. It persists to the state directory.
type Queue struct {
	mu     sync.Mutex
	st     *store.Store
	file   store.Doc
	drafts map[string]*Draft
	now    func() time.Time
}

// NewQueue loads the queue from dir (empty = memory only).
func NewQueue(st *store.Store) (*Queue, error) {
	f := st.Doc("publisher-queue")
	q := &Queue{st: st, file: f, drafts: map[string]*Draft{}, now: time.Now}
	var list []*Draft
	if err := f.Load(&list); err != nil {
		return nil, fmt.Errorf("queue: %w", err)
	}
	if st.Backend() == "postgres" {
		// Individual records supersede the legacy snapshot by draft ID.
		var records []*Draft
		if err := st.PublisherDrafts(&records); err != nil {
			return nil, err
		}
		list = append(list, records...)
	}
	for _, d := range list {
		if d.Status == StatusApproving {
			d.Status = StatusUncertain
			d.Error = "interrupted approval: verify delivery before resolving"
		}
		q.drafts[d.ID] = d
	}
	return q, nil
}

func (q *Queue) persist(changed *Draft) error {
	if q.st.Backend() == "postgres" {
		ok, err := q.st.SaveDraft(changed.ID, changed, changed.Revision-1)
		if err == nil && !ok {
			return ErrNotPending
		}
		return err
	}
	list := make([]*Draft, 0, len(q.drafts))
	for _, d := range q.drafts {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return q.file.Save(list)
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Add queues an action. A draft with the same event id that is still pending
// or published is returned instead of a second one.
func (q *Queue) Add(a Action, preview, by string) (Draft, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if a.EventID != "" {
		for _, d := range q.drafts {
			if d.Action.EventID == a.EventID && d.Status != StatusRejected && d.Status != StatusFailed {
				if (a.BulletinTarget != "" || d.Action.BulletinTarget != "") &&
					(a.BulletinTarget != d.Action.BulletinTarget || a.Title != d.Action.Title || a.Body != d.Action.Body || a.Tool != d.Action.Tool) {
					return Draft{}, ErrBadAction
				}
				return *d, nil
			}
		}
	}
	pending := 0
	for _, d := range q.drafts {
		if d.Status == StatusPending {
			pending++
		}
	}
	if pending >= maxPendingSize {
		return Draft{}, ErrQueueFull
	}
	id := newID()
	for q.drafts[id] != nil {
		id = newID()
	}
	if a.EventID == "" {
		a.EventID = "draft:" + id
	}
	d := &Draft{Revision: 1, ID: id, Action: a, Preview: preview, CreatedBy: by, CreatedAt: q.now().UTC(), Status: StatusPending}
	q.drafts[id] = d
	if err := q.persist(d); err != nil {
		delete(q.drafts, id)
		return Draft{}, err
	}
	return *d, nil
}

// Get returns one draft.
func (q *Queue) Get(id string) (Draft, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	d, ok := q.drafts[id]
	if !ok {
		return Draft{}, false
	}
	return *d, true
}

// List returns drafts with the given status ("" = all), oldest first.
func (q *Queue) List(status string) []Draft {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []Draft
	for _, d := range q.drafts {
		if status == "" || d.Status == status {
			out = append(out, *d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// Counts returns how many drafts have each status.
func (q *Queue) Counts() map[string]int {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[string]int{}
	for _, d := range q.drafts {
		out[d.Status]++
	}
	return out
}

// Begin moves a pending (or failed) draft to approving, exactly once: a
// second approval while one is running, or after it published, is refused.
func (q *Queue) Begin(id, reviewer string) (Draft, error) {
	d, ok := q.Get(id)
	if !ok {
		return Draft{}, ErrNoDraft
	}
	return q.change(id, reviewer, Edit{}, nil, &d.Revision)
}

func (q *Queue) commit(d *Draft, prev Draft) (Draft, error) {
	d.Revision++
	if err := q.persist(d); err != nil {
		*d = prev
		return Draft{}, err
	}
	return *d, nil
}

// Finish records the outcome of an approval.
func (q *Queue) Finish(id string, res *Result, runErr error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	d, ok := q.drafts[id]
	if !ok {
		return ErrNoDraft
	}
	if d.Status != StatusApproving {
		return ErrNotPending
	}
	t := q.now().UTC()
	d.DecidedAt = &t
	if runErr != nil {
		d.Status, d.Error, d.Result = StatusFailed, runErr.Error(), res
	} else {
		d.Status, d.Result = StatusPublished, res
	}
	d.Revision++
	if err := q.persist(d); err != nil {
		d.Revision--
		d.Status = StatusUncertain
		d.Error = "outcome save failed: verify delivery before resolving"
		return err
	}
	return nil
}

// Edit replaces a waiting draft's free text, keeping the proposal as it was
// first made. Only pending or failed drafts can change.
func (q *Queue) Edit(id, reviewer string, e Edit, preview func(Action) string) (Draft, error) {
	return q.change(id, reviewer, e, preview, nil)
}

// A revision supplied by the approval path binds validation, edit and claim.
func (q *Queue) change(id, reviewer string, e Edit, preview func(Action) string, expected *uint64) (Draft, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	d, ok := q.drafts[id]
	if !ok {
		return Draft{}, ErrNoDraft
	}
	if d.Status != StatusPending && d.Status != StatusFailed {
		return Draft{}, fmt.Errorf("%w (status %s)", ErrNotPending, d.Status)
	}
	prev := *d
	if expected != nil && d.Revision != *expected {
		return Draft{}, ErrNotPending
	}
	if !e.Empty() || expected == nil {
		if d.Result != nil && d.Result.Refs["openverse"] != "" {
			return Draft{}, fmt.Errorf("%w: already delivered to OpenVerse", ErrBadAction)
		}
		if d.Action.Template != "" {
			return Draft{}, fmt.Errorf("%w: a templated post has no free text to edit", ErrBadAction)
		}
		if d.Action.Tool == ToolSplatfest || d.Action.Tool == ToolSplatfestReward || d.Action.Tool == ToolEventPublish || d.Action.Tool == ToolEventReward || d.Action.Tool == ToolOfficialGift {
			return Draft{}, fmt.Errorf("%w: %s draft cannot be edited in place", ErrBadAction, d.Action.Tool)
		}
		if d.Original == nil {
			orig := d.Action
			d.Original = &orig
		}
		if e.Body != "" {
			d.Action.Body = e.Body
		}
		if e.Title != "" {
			d.Action.Title = e.Title
		}
		if e.Description != "" {
			d.Action.Description = e.Description
		}
		d.EditedBy = reviewer
		d.Preview = preview(d.Action)
	}
	if expected != nil {
		d.Status, d.Reviewer, d.Error = StatusApproving, reviewer, ""
	}
	return q.commit(d, prev)
}

// Reject discards a pending draft.
func (q *Queue) Reject(id, reviewer, reason string) (Draft, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	d, ok := q.drafts[id]
	if !ok {
		return Draft{}, ErrNoDraft
	}
	if d.Status != StatusPending && d.Status != StatusFailed && d.Status != StatusUncertain {
		return Draft{}, fmt.Errorf("%w (status %s)", ErrNotPending, d.Status)
	}
	prev := *d
	t := q.now().UTC()
	d.Status, d.Reviewer, d.DecidedAt, d.RejectReason = StatusRejected, reviewer, &t, reason
	return q.commit(d, prev)
}
