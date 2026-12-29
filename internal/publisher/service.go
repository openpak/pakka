package publisher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"pakka/internal/store"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// SplatfestBackend executes staff-approved Splatfest schedule/pack publishes and
// Rewards badge grants on the target owner services.
type SplatfestBackend interface {
	Publish(ctx context.Context, plan SplatfestPlan) (Result, error)
	GrantRewards(ctx context.Context, actor string, plan SplatfestRewardPlan) (Result, error)
}

// LiveEventsBackend executes staff-approved live-event publishes and Rewards
// grants across Splatoon 3, Mario Kart, ARMS, Pokémon SV, and Tetris 99.
type LiveEventsBackend interface {
	Publish(ctx context.Context, plan EventPlan) (Result, error)
	GrantRewards(ctx context.Context, actor string, plan EventRewardPlan) (Result, error)
}

// OfficialGiftBackend executes staff-approved PakkaOfficial gift drops.
type OfficialGiftBackend interface {
	ExecuteOfficialGift(ctx context.Context, actor string, plan OfficialGiftPlan) (Result, error)
}

// Service is the publisher: it checks scopes, categories and the kill
// switch, queues what needs a reviewer, runs what may go out, and audits
// all of it.
type Service struct {
	OnMirrorFailure func()
	cfg             Config
	ov              OpenVerse
	news            NewsAdmin
	sf              SplatfestBackend
	le              LiveEventsBackend
	og              OfficialGiftBackend
	queue           *Queue
	audit           *Audit
	done            *doneStore
	mir             *mirrorState
	killed          atomic.Bool
	log             *slog.Logger
	// Notify tells staff about a new draft or a failed publish; may be nil.
	Notify func(msg string)
	// FetchImage loads an image from our own assets; replaceable in tests.
	FetchImage     func(ctx context.Context, url string) (string, error)
	newsMu         sync.Mutex
	bulletins      *bulletinPublisher
	catalogUpdates bool
}

// New builds the service. ov and news may be nil when unconfigured; actions
// that need them then fail with ErrNotConfigured.
func New(cfg Config, ov OpenVerse, news NewsAdmin, log *slog.Logger) (*Service, error) {
	st := cfg.Store
	if st == nil && cfg.StateDir != "" {
		var err error
		if st, err = store.OpenFiles(cfg.StateDir); err != nil {
			return nil, err
		}
	}
	q, err := NewQueue(st)
	if err != nil {
		return nil, err
	}
	a, err := NewAudit(st, log)
	if err != nil {
		return nil, err
	}
	d, err := newDoneStore(st)
	if err != nil {
		return nil, err
	}
	m, err := newMirrorState(st)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, ov: ov, news: news, queue: q, audit: a, done: d, mir: m, log: log}
	s.killed.Store(cfg.Kill)
	s.FetchImage = func(ctx context.Context, u string) (string, error) { return FetchImage(ctx, u, cfg.ImageHosts) }
	return s, nil
}

// Queue exposes the review queue.
func (s *Service) Queue() *Queue { return s.queue }

// Audit exposes the audit log.
func (s *Service) Audit() *Audit { return s.audit }

// Config returns the configuration.
func (s *Service) Config() Config { return s.cfg }

// SetSplatfest attaches the Splatfest publish backend.
func (s *Service) SetSplatfest(b SplatfestBackend) { s.sf = b }

// SetLiveEvents attaches the live-events backend.
func (s *Service) SetLiveEvents(b LiveEventsBackend) { s.le = b }

// SetOfficialEvents attaches the PakkaOfficial gift-drop backend.
func (s *Service) SetOfficialEvents(b OfficialGiftBackend) { s.og = b }

// ResolveCommunity returns the matching OpenVerse community when found, else fallbackName.
func (s *Service) ResolveCommunity(ctx context.Context, preferred CommunityRef, fallbackName string) CommunityRef {
	if s != nil && s.ov != nil && (preferred != CommunityRef{}) {
		if c, ok, err := s.ov.FindCommunity(ctx, preferred); err == nil && ok && c.ID != "" {
			return CommunityRef{ID: c.ID, Name: c.Name}
		}
	}
	return CommunityRef{Name: fallbackName}
}

// Killed reports the kill switch.
func (s *Service) Killed() bool { return s.killed.Load() }

// Kill engages the kill switch at runtime. There is deliberately no way to
// release it except changing the environment and restarting.
func (s *Service) Kill(by string) {
	s.killed.Store(true)
	_ = s.audit.Record(AuditEntry{Actor: by, Event: "killed", Detail: "kill switch engaged at runtime"})
}

var toolScope = map[string]Scope{
	ToolChat:            ScopeChatPublish,
	ToolPost:            ScopeOpenVersePost,
	ToolCommunity:       ScopeOpenVerseCommunity,
	ToolNews:            ScopeNewsPublish,
	ToolBoss:            ScopeBossQueue,
	ToolSplatfest:       ScopeSplatfestPublish,
	ToolSplatfestReward: ScopeRewardsGrant,
	ToolEventPublish:    ScopeEventsPublish,
	ToolEventReward:     ScopeRewardsGrant,
	ToolOfficialGift:    ScopeEventsPublish,
}

// validate normalises and checks an action's shape (not its permissions).
func (s *Service) validate(a *Action) error {
	if _, ok := toolScope[a.Tool]; !ok {
		return fmt.Errorf("%w: unknown tool %q", ErrBadAction, a.Tool)
	}
	known := false
	for _, c := range AllCategories() {
		known = known || c == a.Category
	}
	if !known {
		return fmt.Errorf("%w: unknown category %q", ErrBadAction, a.Category)
	}
	if a.Template != "" && a.Body != "" {
		return fmt.Errorf("%w: a templated action takes facts, not free text", ErrBadAction)
	}
	switch a.Tool {
	case ToolChat:
		if a.Category != CatAnnounce || !bulletinKey.MatchString(a.Bulletin) || a.Revision < 1 || a.Revision > 1000000 || strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Body) == "" || len(a.Title) > 180 || len(a.Body) > 4000 || a.Template != "" || a.SendAsNews || a.Discuss || a.ImageURL != "" {
			return ErrBadAction
		}
		if s.bulletins != nil && !s.bulletins.validText(*a) {
			return ErrBadAction
		}
		a.EventID = fmt.Sprintf("community:%s:%d", a.Bulletin, a.Revision)
	case ToolPost:
		if a.Template == "" && strings.TrimSpace(a.Body) == "" {
			return fmt.Errorf("%w: a post needs text or a template", ErrBadAction)
		}
		if a.Community == (CommunityRef{}) {
			return fmt.Errorf("%w: a post needs a community", ErrBadAction)
		}
		if a.SendAsNews && strings.TrimSpace(a.ImageURL) == "" {
			return fmt.Errorf("%w: send_as_news requires an image_url (game screenshot or custom cover image)", ErrBadAction)
		}
		if a.Template != "" {
			if _, _, err := RenderTemplate(a.Category, a.Template, a.Facts); err != nil {
				return err
			}
		}
	case ToolCommunity:
		if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Description) == "" {
			return fmt.Errorf("%w: a community needs a title and a description", ErrBadAction)
		}
	case ToolNews:
		if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Body) == "" {
			return fmt.Errorf("%w: a News article needs a title and text", ErrBadAction)
		}
		if strings.TrimSpace(a.ImageURL) == "" {
			return fmt.Errorf("%w: a Switch News article needs an image_url (game screenshot or custom cover image)", ErrBadAction)
		}
	case ToolSplatfest:
		if a.Category != CatSplatfest {
			return fmt.Errorf("%w: splatfest.publish requires category %q", ErrBadAction, CatSplatfest)
		}
		if err := a.Splatfest.Validate(); err != nil {
			return err
		}
	case ToolSplatfestReward:
		if a.Category != CatSplatfest {
			return fmt.Errorf("%w: splatfest.reward requires category %q", ErrBadAction, CatSplatfest)
		}
		if err := a.SplatfestReward.Validate(); err != nil {
			return err
		}
	case ToolEventPublish:
		if err := a.LiveEvent.Validate(); err != nil {
			return err
		}
		if wantCat := EventKindCategory(a.LiveEvent.Kind); a.Category != wantCat {
			return fmt.Errorf("%w: events.publish (%s) requires category %q", ErrBadAction, a.LiveEvent.Kind, wantCat)
		}
	case ToolEventReward:
		if err := a.LiveEventReward.Validate(); err != nil {
			return err
		}
		if wantCat := EventKindCategory(a.LiveEventReward.Kind); a.Category != wantCat {
			return fmt.Errorf("%w: events.reward (%s) requires category %q", ErrBadAction, a.LiveEventReward.Kind, wantCat)
		}
	case ToolOfficialGift:
		if a.Category != CatLiveEvent {
			return fmt.Errorf("%w: official.gift_drop requires category %q", ErrBadAction, CatLiveEvent)
		}
		if err := a.OfficialGift.Validate(); err != nil {
			return err
		}
		if a.EventID == "" {
			a.EventID = a.OfficialGift.EventID
		}
	}
	if a.ImageURL != "" && a.Tool != ToolPost && a.Tool != ToolNews {
		return fmt.Errorf("%w: only posts and News articles take an image", ErrBadAction)
	}
	return nil
}

// autoEligible is the whole auto-publish rule: Pakka's own job, a post, one
// of the factual categories, text from a template (no free text), and no
// News side effect. Nothing else ever publishes without a reviewer.
func autoEligible(actor Actor, a Action) bool {
	return actor.Kind == KindSystem && a.Tool == ToolPost && IsAutoCategory(a.Category) &&
		a.Template != "" && a.Body == "" && !a.SendAsNews
}

func (s *Service) deny(actor Actor, a Action, err error) error {
	_ = s.audit.Record(AuditEntry{Actor: actor.Name, Event: "denied", Tool: a.Tool, Category: a.Category, EventID: a.EventID, Detail: err.Error()})
	return err
}

// Submit is the one entry point for an action. now=true lets a staff actor
// publish immediately (it is their own approval); everything else either
// auto-publishes under the rule above or is queued.
func (s *Service) Submit(ctx context.Context, actor Actor, a Action, now bool) (Outcome, error) {
	if a.Tool == ToolChat {
		if now || actor.Kind != KindStaff || !strings.HasPrefix(actor.Name, "staff:web:") || !actor.Scopes[ScopeChatPublish] {
			return Outcome{}, s.deny(actor, a, ErrForbidden)
		}
		a.BulletinTarget = s.bulletinTarget()
		if !s.BulletinsEnabled() {
			return Outcome{}, ErrNotConfigured
		}
	}
	if err := s.validate(&a); err != nil {
		return Outcome{}, s.deny(actor, a, err)
	}
	if !s.cfg.Categories[a.Category] {
		return Outcome{}, s.deny(actor, a, fmt.Errorf("%w: %s", ErrCategoryDisabled, a.Category))
	}
	switch {
	case autoEligible(actor, a):
		if !actor.Scopes[toolScope[a.Tool]] {
			return Outcome{}, s.deny(actor, a, ErrForbidden)
		}
		res, err := s.run(ctx, actor.Name, a)
		if err != nil {
			return Outcome{}, err
		}
		return Outcome{Mode: "published", Result: &res}, nil
	case now && actor.Kind == KindStaff:
		if !actor.Scopes[toolScope[a.Tool]] || !actor.Scopes[ScopeApprove] {
			return Outcome{}, s.deny(actor, a, ErrForbidden)
		}
		if a.EventID == "" {
			a.EventID = "staff:" + newID()
		}
		res, err := s.run(ctx, actor.Name, a)
		if err != nil {
			return Outcome{}, err
		}
		return Outcome{Mode: "published", Result: &res}, nil
	default:
		if !actor.Scopes[ScopeDraft] {
			return Outcome{}, s.deny(actor, a, ErrForbidden)
		}
		d, err := s.queue.Add(a, s.preview(a), actor.Name)
		if err != nil {
			return Outcome{}, err
		}
		_ = s.audit.Record(AuditEntry{Actor: actor.Name, Event: "queued", Tool: a.Tool, Category: a.Category, EventID: d.Action.EventID, DraftID: d.ID, Detail: d.Preview})
		if s.Notify != nil && a.Tool != ToolChat {
			s.Notify(fmt.Sprintf("[Pakka - publisher] draft #%s waiting for approval (%s/%s): %s", d.ID, a.Tool, a.Category, truncRunes(d.Preview, 300)))
		}
		return Outcome{Mode: "queued", DraftID: d.ID}, nil
	}
}

// Approve releases a draft: the reviewer needs the approve scope and the
// tool's scope, and the kill switch and category must allow it. Approving
// twice cannot publish twice (the queue lets one approval through and the
// event id repeats safely on the far side).
func (s *Service) Approve(ctx context.Context, reviewer Actor, id string) (Draft, error) {
	return s.ApproveEdited(ctx, reviewer, id, Edit{})
}

// ApproveEdited is Approve after the reviewer rewrote the draft's free text.
// The edit is checked and audited (with the proposed text kept on the draft)
// before anything is published; a failed check changes nothing.
func (s *Service) ApproveEdited(ctx context.Context, reviewer Actor, id string, edit Edit) (Draft, error) {
	d, ok := s.queue.Get(id)
	if !ok {
		return Draft{}, ErrNoDraft
	}
	a := d.Action
	if a.Tool == ToolChat && (reviewer.Kind != KindStaff || !strings.HasPrefix(reviewer.Name, "staff:web:") || reviewer.Name == d.CreatedBy) {
		return Draft{}, s.deny(reviewer, a, ErrForbidden)
	}
	if !reviewer.Scopes[ScopeApprove] || !reviewer.Scopes[toolScope[a.Tool]] || (a.SendAsNews && !reviewer.Scopes[toolScope[ToolNews]]) {
		return Draft{}, s.deny(reviewer, a, ErrForbidden)
	}
	if !s.cfg.Categories[a.Category] {
		return Draft{}, s.deny(reviewer, a, fmt.Errorf("%w: %s", ErrCategoryDisabled, a.Category))
	}
	if s.Killed() {
		return Draft{}, s.deny(reviewer, a, ErrKilled)
	}
	if a.Tool == ToolChat && (!s.BulletinsEnabled() || a.BulletinTarget != s.bulletinTarget()) {
		return Draft{}, s.deny(reviewer, a, ErrNotConfigured)
	}
	if a.Tool == ToolChat && s.bulletins != nil && (s.validate(&a) != nil || d.Preview != s.preview(a)) {
		return Draft{}, ErrBadAction
	}
	if edit.Revision != nil && *edit.Revision != d.Revision {
		return Draft{}, ErrNotPending
	}
	if !edit.Empty() {
		edited := a
		if edit.Body != "" {
			edited.Body = edit.Body
		}
		if edit.Title != "" {
			edited.Title = edit.Title
		}
		if edit.Description != "" {
			edited.Description = edit.Description
		}
		if a.Tool == ToolChat && s.bulletins != nil && !slices.Equal(s.bulletins.audience(a), s.bulletins.audience(edited)) {
			return Draft{}, ErrBadAction
		}
		if err := s.validate(&edited); err != nil {
			return Draft{}, err
		}
	}
	claimed, err := s.queue.change(id, reviewer.Name, edit, s.preview, &d.Revision)
	if err != nil {
		return Draft{}, err
	}
	a = claimed.Action
	if !edit.Empty() {
		_ = s.audit.Record(AuditEntry{Actor: reviewer.Name, Event: "edited", Tool: a.Tool, Category: a.Category, EventID: a.EventID, DraftID: id, Detail: claimed.Preview})
	}

	_ = s.audit.Record(AuditEntry{Actor: reviewer.Name, Event: "approved", Tool: a.Tool, Category: a.Category, EventID: a.EventID, DraftID: id})
	var res Result
	if a.Tool == ToolPost && a.SendAsNews && claimed.Result != nil && claimed.Result.Refs["openverse"] != "" {
		text, e := postText(a)
		if e != nil {
			return Draft{}, e
		}
		a.Tool = ToolNews
		a.Body = text
		if a.Title == "" {
			a.Title = firstLine(text)
		}
		news, e := s.run(ctx, reviewer.Name, a)
		err = e
		res = combineDelivery(*claimed.Result, news, err)
	} else {
		res, err = s.run(ctx, reviewer.Name, a)
	}
	if err == nil && res.Status == "blocked" {
		err = errors.New(res.Detail)
	}
	if saveErr := s.queue.Finish(id, &res, err); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("delivery uncertain: %w", saveErr))
	}
	d, _ = s.queue.Get(id)
	return d, err
}

// Reject discards a draft.
func (s *Service) Reject(reviewer Actor, id string) (Draft, error) {
	return s.RejectWithReason(reviewer, id, "")
}

// RejectWithReason discards a draft and records why.
func (s *Service) RejectWithReason(reviewer Actor, id, reason string) (Draft, error) {
	if !reviewer.Scopes[ScopeApprove] {
		return Draft{}, s.deny(reviewer, Action{}, ErrForbidden)
	}
	reason = truncRunes(strings.TrimSpace(reason), 500)
	d, err := s.queue.Reject(id, reviewer.Name, reason)
	if err != nil {
		return Draft{}, err
	}
	_ = s.audit.Record(AuditEntry{Actor: reviewer.Name, Event: "rejected", Tool: d.Action.Tool, Category: d.Action.Category, EventID: d.Action.EventID, DraftID: id, Detail: reason})
	return d, nil
}

// DraftHistory is every audit line for one draft, oldest first.
func (s *Service) DraftHistory(id string) ([]AuditEntry, error) {
	d, ok := s.queue.Get(id)
	if !ok {
		return nil, ErrNoDraft
	}
	return s.audit.ForDraft(id, d.Action.EventID)
}

// run executes one action: kill switch, configuration, audit-before-publish
// (refused when the audit log cannot be written), then the tool.
func (s *Service) run(ctx context.Context, by string, a Action) (Result, error) {
	if s.Killed() {
		_ = s.audit.Record(AuditEntry{Actor: by, Event: "denied", Tool: a.Tool, Category: a.Category, EventID: a.EventID, Detail: ErrKilled.Error()})
		return Result{}, ErrKilled
	}
	if err := s.audit.Record(AuditEntry{Actor: by, Event: "attempt", Tool: a.Tool, Category: a.Category, EventID: a.EventID, Detail: s.preview(a)}); err != nil {
		return Result{}, fmt.Errorf("refusing to publish: %w", err)
	}
	res, err := s.execute(ctx, by, a)
	ev := AuditEntry{Outcome: res.Status, Actor: by, Tool: a.Tool, Category: a.Category, EventID: a.EventID}
	switch {
	case err != nil:
		ev.Event, ev.Detail = "failed", err.Error()
	case res.Status == "blocked":
		ev.Event, ev.Detail = "blocked", res.Detail
	default:
		ev.Event, ev.Detail = "published", res.Status+" "+refsString(res.Refs)
	}
	_ = s.audit.Record(ev)
	return res, err
}

func refsString(m map[string]string) string {
	var parts []string
	for _, k := range []string{"post", "url", "community", "articles", "build", "game", "fest", "kind", "event", "data_ids", "item", "granted", "delivered", "skipped_opt_out", "start_at", "already_owned", "unknown"} {
		if v := m[k]; v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, " ")
}

func (s *Service) execute(ctx context.Context, actor string, a Action) (Result, error) {
	switch a.Tool {
	case ToolChat:
		return s.publishChat(ctx, a)
	case ToolPost:
		return s.execPost(ctx, a)
	case ToolCommunity:
		return s.execCommunity(ctx, a)
	case ToolNews:
		return s.execNews(ctx, a)
	case ToolBoss:
		// No BOSS sender yet: nn-boss is not wired for Pakka and no BOSS
		// keys are provisioned to it. Say so rather than pretend.
		return Result{Status: "blocked", Detail: "blocked: no BOSS keys"}, nil
	case ToolSplatfest:
		return s.execSplatfest(ctx, a)
	case ToolSplatfestReward:
		return s.execSplatfestReward(ctx, actor, a)
	case ToolEventPublish:
		return s.execLiveEvent(ctx, a)
	case ToolEventReward:
		return s.execLiveEventReward(ctx, actor, a)
	case ToolOfficialGift:
		return s.execOfficialGift(ctx, actor, a)
	}
	return Result{}, fmt.Errorf("%w: %s", ErrBadAction, a.Tool)
}

func (s *Service) execLiveEvent(ctx context.Context, a Action) (Result, error) {
	if s.le == nil {
		return Result{}, ErrNotConfigured
	}
	if a.LiveEvent == nil {
		return Result{}, fmt.Errorf("%w: live event plan is required", ErrBadAction)
	}
	if a.EventID != "" {
		key := "event:" + a.EventID
		if r, ok := s.done.get(key); ok {
			r.Status = "exists"
			return r, nil
		}
	}
	res, err := s.le.Publish(ctx, *a.LiveEvent)
	if err != nil {
		return Result{}, err
	}
	if a.EventID != "" && (res.Status == "published" || res.Status == "granted") {
		_ = s.done.put("event:"+a.EventID, res)
	}
	return res, nil
}

func (s *Service) execLiveEventReward(ctx context.Context, actor string, a Action) (Result, error) {
	if s.le == nil {
		return Result{}, ErrNotConfigured
	}
	if a.LiveEventReward == nil {
		return Result{}, fmt.Errorf("%w: event reward plan is required", ErrBadAction)
	}
	if a.EventID != "" {
		key := "event:" + a.EventID
		if r, ok := s.done.get(key); ok {
			r.Status = "exists"
			return r, nil
		}
	}
	res, err := s.le.GrantRewards(ctx, actor, *a.LiveEventReward)
	if err != nil {
		return Result{}, err
	}
	if a.EventID != "" && (res.Status == "published" || res.Status == "granted") {
		_ = s.done.put("event:"+a.EventID, res)
	}
	return res, nil
}

func (s *Service) execOfficialGift(ctx context.Context, actor string, a Action) (Result, error) {
	if s.og == nil {
		return Result{}, ErrNotConfigured
	}
	if a.OfficialGift == nil {
		return Result{}, fmt.Errorf("%w: official gift plan is required", ErrBadAction)
	}
	if a.EventID != "" {
		key := "official-gift:" + a.EventID
		if r, ok := s.done.get(key); ok {
			r.Status = "exists"
			return r, nil
		}
	}
	res, err := s.og.ExecuteOfficialGift(ctx, actor, *a.OfficialGift)
	if err != nil {
		return Result{}, err
	}
	if a.EventID != "" && (res.Status == "published" || res.Status == "scheduled") {
		_ = s.done.put("official-gift:"+a.EventID, res)
	}
	return res, nil
}

func (s *Service) execSplatfestReward(ctx context.Context, actor string, a Action) (Result, error) {
	if s.sf == nil {
		return Result{}, ErrNotConfigured
	}
	if a.SplatfestReward == nil {
		return Result{}, fmt.Errorf("%w: splatfest reward plan is required", ErrBadAction)
	}
	if a.EventID != "" {
		key := "splatfest:" + a.EventID
		if r, ok := s.done.get(key); ok {
			r.Status = "exists"
			return r, nil
		}
	}
	res, err := s.sf.GrantRewards(ctx, actor, *a.SplatfestReward)
	if err != nil {
		return Result{}, err
	}
	if a.EventID != "" && (res.Status == "published" || res.Status == "granted") {
		_ = s.done.put("splatfest:"+a.EventID, res)
	}
	return res, nil
}

func (s *Service) execSplatfest(ctx context.Context, a Action) (Result, error) {
	if s.sf == nil {
		return Result{}, ErrNotConfigured
	}
	if a.Splatfest == nil {
		return Result{}, fmt.Errorf("%w: splatfest plan is required", ErrBadAction)
	}
	if a.EventID != "" {
		key := "splatfest:" + a.EventID
		if r, ok := s.done.get(key); ok {
			r.Status = "exists"
			return r, nil
		}
	}
	res, err := s.sf.Publish(ctx, *a.Splatfest)
	if err != nil {
		return Result{}, err
	}
	if a.EventID != "" && (res.Status == "published" || res.Status == "granted") {
		_ = s.done.put("splatfest:"+a.EventID, res)
	}
	return res, nil
}

// postText is the text of a post from its template or free text.
func postText(a Action) (string, error) {
	if a.Template == "" {
		return strings.TrimSpace(a.Body), nil
	}
	title, body, err := RenderTemplate(a.Category, a.Template, a.Facts)
	if err != nil {
		return "", err
	}
	if a.Category == CatNewsMirror && title != "" {
		return title + "\n" + body, nil
	}
	return body, nil
}

func (s *Service) execPost(ctx context.Context, a Action) (Result, error) {
	if s.ov == nil {
		return Result{}, ErrNotConfigured
	}
	text, err := postText(a)
	if err != nil {
		return Result{}, err
	}
	var image string
	if a.ImageURL != "" {
		if image, err = s.FetchImage(ctx, a.ImageURL); err != nil {
			return Result{}, err
		}
	}
	pr, err := s.ov.Post(ctx, PostRequest{EventID: a.EventID, Community: a.Community, Body: text, Image: image, Discuss: a.Discuss})
	if err != nil {
		return Result{}, err
	}
	res := Result{Status: "published", Refs: map[string]string{"post": pr.ID, "url": pr.URL, "community": pr.CommunityID}}
	if !pr.Created {
		res.Status = "exists"
	} else if pr.ID != "" && pr.CommunityID != "" {
		s.notifyWebsiteMentions(ctx, map[string]any{
			"source":    "",
			"community": pr.CommunityID,
			"root":      pr.ID,
			"post":      pr.ID,
			"body":      text,
		})
	}
	if a.SendAsNews {
		res.Refs["openverse"] = res.Status
		na := a
		na.Tool = ToolNews
		if na.Title == "" {
			na.Title = firstLine(text)
		}
		na.Body = text
		nres, err := s.execNews(ctx, na)
		if err != nil {
			res = combineDelivery(res, nres, err)
			return res, fmt.Errorf("post published (%s) but News failed: %w", pr.URL, err)
		}
		res = combineDelivery(res, nres, nil)
	}
	return res, nil
}

func (s *Service) execCommunity(ctx context.Context, a Action) (Result, error) {
	if s.ov == nil {
		return Result{}, ErrNotConfigured
	}
	cr, err := s.ov.EnsureCommunity(ctx, CommunityRequest{
		Name: strings.TrimSpace(a.Title), Description: strings.TrimSpace(a.Description), TitleIDs: a.TitleIDs,
	})
	if err != nil {
		return Result{}, err
	}
	st := "published"
	if !cr.Created {
		st = "exists"
	}
	return Result{Status: st, Refs: map[string]string{"community": cr.ID, "url": cr.URL}}, nil
}

func (s *Service) preview(a Action) string {
	switch a.Tool {
	case ToolChat:
		if a.BulletinTarget != "" && s.BulletinsEnabled() && s.bulletins != nil {
			return fmt.Sprintf("Pakka Updates · %s · %s · revision %d · roles %v\n%s", a.BulletinTarget, a.Bulletin, a.Revision, s.bulletins.audience(a), bulletinText(a))
		}
		return fmt.Sprintf("Pakka Updates · %s · revision %d · %s\n%s", a.Bulletin, a.Revision, a.Title, a.Body)
	case ToolPost:
		text, err := postText(a)
		if err != nil {
			text = "(invalid: " + err.Error() + ")"
		}
		extra := ""
		if a.ImageURL != "" {
			extra += " +image"
		}
		if a.Discuss {
			extra += " +discuss"
		}
		if a.SendAsNews {
			extra += " +News"
		}
		return fmt.Sprintf("post to %s%s: %s", refName(a.Community), extra, truncRunes(text, 280))
	case ToolCommunity:
		return fmt.Sprintf("create community %q: %s", a.Title, truncRunes(a.Description, 200))
	case ToolNews:
		return fmt.Sprintf("News %q to %s: %s", a.Title, channelsLabel(a), truncRunes(a.Body, 200))
	case ToolBoss:
		return "BOSS notification: " + truncRunes(a.Title+" "+a.Body, 200)
	case ToolSplatfest:
		if a.Splatfest == nil {
			return "publish Splatfest (missing plan)"
		}
		p := a.Splatfest
		teams := strings.Join(p.Teams, " vs ")
		if p.Game == "s1" {
			return fmt.Sprintf("publish %s Splatfest #%s (%s, stages %v, start %s)", p.Game, p.ID, teams, p.Stages, p.Start.UTC().Format(time.RFC3339))
		}
		if p.Game == "s2" {
			return fmt.Sprintf("publish %s Splatfest #%s (%s, start %s)", p.Game, p.ID, teams, p.Start.UTC().Format(time.RFC3339))
		}
		return fmt.Sprintf("publish %s Splatfest %s (%s, pack %s, start %s)", p.Game, p.ID, teams, p.GameData, p.Start.UTC().Format(time.RFC3339))
	case ToolSplatfestReward:
		if a.SplatfestReward == nil {
			return "grant Splatfest rewards (missing plan)"
		}
		r := a.SplatfestReward
		filter := fmt.Sprintf("min %d match(es)", r.MinMatches)
		if r.WinnerOnly {
			filter += ", winning team only"
		} else if r.Team != "" {
			filter += ", team " + r.Team
		}
		return fmt.Sprintf("grant %s reward %s for %s Splatfest %s (%s)", r.Kind, r.ItemID, r.Game, r.FestID, filter)
	case ToolEventPublish:
		if a.LiveEvent == nil {
			return "publish live event (missing plan)"
		}
		p := a.LiveEvent
		label := p.ID
		if p.Title != "" && p.Title != p.ID {
			if label != "" {
				label += " " + p.Title
			} else {
				label = p.Title
			}
		}
		if label == "" {
			label = "(new)"
		}
		return fmt.Sprintf("publish %s %s", p.Kind, label)
	case ToolEventReward:
		if a.LiveEventReward == nil {
			return "grant live event rewards (missing plan)"
		}
		r := a.LiveEventReward
		filter := fmt.Sprintf("min %d", r.MinMatches)
		if r.WinnerOnly {
			filter += ", winner only"
		} else if r.Team != "" {
			filter += ", team " + r.Team
		}
		return fmt.Sprintf("grant %s reward %s for %s %s (%s)", r.RewardKind, r.ItemID, r.Kind, r.EventID, filter)
	case ToolOfficialGift:
		if a.OfficialGift == nil {
			return "deliver official gift drop (missing plan)"
		}
		p := a.OfficialGift
		title := p.Title
		if title == "" {
			title = p.EventID
		}
		extra := fmt.Sprintf("channel=%s", p.Channel)
		if p.ItemID != 0 {
			extra += fmt.Sprintf(", item=0x%04x", p.ItemID)
		}
		if p.StartAt != nil && !p.StartAt.IsZero() {
			extra += ", start=" + p.StartAt.UTC().Format(time.RFC3339)
		}
		return fmt.Sprintf("official gift drop [%s] %s (%s)", p.Game, title, extra)
	}
	return a.Tool
}

func channelsLabel(a Action) string {
	if len(a.Channels) > 0 {
		return strings.Join(a.Channels, ",")
	}
	return "the fitting channels"
}

func refName(r CommunityRef) string {
	switch {
	case r.Name != "":
		return r.Name
	case r.TitleID != "":
		return "title " + r.TitleID
	}
	return "community " + r.ID
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return truncRunes(line, 100)
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func validUTF8(s string) bool { return utf8.ValidString(s) }

// DeletePost removes one of Pakka's own OpenVerse posts (rollback, test
// cleanup). Staff only, audited; OpenVerse only ever deletes Pakka's posts.
func (s *Service) DeletePost(ctx context.Context, by Actor, id string) error {
	if s.ov == nil {
		return ErrNotConfigured
	}
	a := Action{Tool: ToolPost, EventID: id}
	if !by.Scopes[ScopeOpenVersePost] || !by.Scopes[ScopeApprove] {
		return s.deny(by, a, ErrForbidden)
	}
	if err := s.audit.Record(AuditEntry{Actor: by.Name, Event: "attempt", Tool: ToolPost, EventID: id, Detail: "delete post"}); err != nil {
		return fmt.Errorf("refusing to delete: %w", err)
	}
	err := s.ov.DeletePost(ctx, id)
	ev := AuditEntry{Actor: by.Name, Tool: ToolPost, EventID: id, Event: "deleted"}
	if err != nil {
		ev.Event, ev.Detail = "failed", err.Error()
	}
	_ = s.audit.Record(ev)
	return err
}

func combineDelivery(post, news Result, err error) Result {
	refs := map[string]string{}
	for k, v := range post.Refs {
		refs[k] = v
	}
	if err != nil {
		refs["news"] = "failed"
		return Result{Status: "partial", Refs: refs, Detail: "post published, News failed: " + err.Error()}
	}
	for k, v := range news.Refs {
		refs[k] = v
	}
	refs["news"] = news.Status
	return Result{Status: news.Status, Refs: refs}
}
