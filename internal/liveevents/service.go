package liveevents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/splatfest"
	"pakka/internal/store"
)

const watcherStateDoc = "liveevents_watcher"

// Options wires downstream game event backends, Rewards, publisher, and store.
type Options struct {
	S3        *S3Client
	MK8       *MKClient
	MK8D      *MKClient
	Arms      *ArmsClient
	BCAT      *BCATClient
	T99       *T99Client
	Rewards   *splatfest.RewardsClient
	Publisher *publisher.Service
	Store     *store.Store
	Log       *slog.Logger
}

// Service coordinates status checks, dry-run validation, approved publishing, cancellation,
// lifecycle announcements, and reward grants across all live-event games.
type Service struct {
	s3      *S3Client
	mk8     *MKClient
	mk8d    *MKClient
	arms    *ArmsClient
	bcat    *BCATClient
	t99     *T99Client
	rewards *splatfest.RewardsClient
	pub     *publisher.Service
	st      *store.Store
	log     *slog.Logger

	nowFn func() time.Time

	mu    sync.Mutex
	state watcherState
}

type watcherState struct {
	Baselined bool              `json:"baselined"`
	Seen      map[string]string `json:"seen"` // "<kind>:<id>" -> normalized phase
}

// New constructs a live-events service and loads persisted watcher state if present.
func New(opts Options) (*Service, error) {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	s := &Service{
		s3:      opts.S3,
		mk8:     opts.MK8,
		mk8d:    opts.MK8D,
		arms:    opts.Arms,
		bcat:    opts.BCAT,
		t99:     opts.T99,
		rewards: opts.Rewards,
		pub:     opts.Publisher,
		st:      opts.Store,
		log:     log,
		nowFn:   time.Now,
		state:   watcherState{Seen: map[string]string{}},
	}
	if s.st != nil {
		if err := s.st.Doc(watcherStateDoc).Load(&s.state); err != nil {
			return nil, fmt.Errorf("load liveevents watcher state: %w", err)
		}
		if s.state.Seen == nil {
			s.state.Seen = map[string]string{}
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

// Enabled reports whether at least one live-event backend client is configured.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	return s.s3.Configured() || s.mk8.Configured() || s.mk8d.Configured() ||
		s.arms.Configured() || s.bcat.Configured()
}

func (s *Service) mkClient(kind string) *MKClient {
	if kind == KindMK8Cup {
		return s.mk8
	}
	return s.mk8d
}

func (s *Service) canGrantKind(kind string) bool {
	meta, ok := MetaFor(kind)
	if !ok || !meta.RewardsSupported || s.rewards == nil || !s.rewards.Configured() {
		return false
	}
	switch kind {
	case KindS3BigRun, KindS3EggstraWork, KindS3Challenge:
		return s.s3.CanPublish()
	case KindMK8Cup:
		return s.mk8.CanPublish()
	case KindMK8DCup:
		return s.mk8d.CanPublish()
	case KindArmsPartyCrash:
		return s.arms.CanPublish()
	case KindT99MaximusCup:
		return s.t99 != nil && s.t99.Configured()
	default:
		return false
	}
}

func wantKindSet(kind string) (map[string]bool, error) {
	k := strings.TrimSpace(kind)
	if k == "" || strings.EqualFold(k, "all") {
		all := make(map[string]bool, len(AllKinds()))
		for _, ak := range AllKinds() {
			all[ak] = true
		}
		return all, nil
	}
	if !IsValidKind(k) {
		return nil, fmt.Errorf("unknown event kind %q", kind)
	}
	return map[string]bool{k: true}, nil
}

// Snapshot gathers live status for one event kind or all kinds.
func (s *Service) Snapshot(ctx context.Context, kind string) (Snapshot, error) {
	return s.snapshotAt(ctx, kind, s.now())
}

func (s *Service) snapshotAt(ctx context.Context, kind string, now time.Time) (Snapshot, error) {
	want, err := wantKindSet(kind)
	if err != nil {
		return Snapshot{}, err
	}
	now = now.UTC()
	out := Snapshot{
		CheckedAt:       now,
		CanGrantRewards: s.rewards != nil && s.rewards.Configured(),
		Kinds:           map[string]KindStatus{},
	}

	if want[KindS3BigRun] || want[KindS3EggstraWork] || want[KindS3Challenge] {
		s.collectS3Status(ctx, want, out.Kinds)
	}
	if want[KindMK8Cup] {
		out.Kinds[KindMK8Cup] = s.collectMKStatus(ctx, KindMK8Cup, now)
	}
	if want[KindMK8DCup] {
		out.Kinds[KindMK8DCup] = s.collectMKStatus(ctx, KindMK8DCup, now)
	}
	if want[KindArmsPartyCrash] {
		out.Kinds[KindArmsPartyCrash] = s.collectArmsStatus(ctx)
	}
	if want[KindSVTeraRaid] {
		out.Kinds[KindSVTeraRaid] = s.collectSVStatus(ctx, now)
	}
	if want[KindT99MaximusCup] {
		out.Kinds[KindT99MaximusCup] = s.collectT99Status(ctx, now)
	}

	for k, ks := range out.Kinds {
		ks.CanRewards = s.canGrantKind(k)
		out.Kinds[k] = ks
	}
	return out, nil
}

func (s *Service) collectS3Status(ctx context.Context, want map[string]bool, dst map[string]KindStatus) {
	if !s.s3.Configured() {
		for _, k := range []string{KindS3BigRun, KindS3EggstraWork, KindS3Challenge} {
			if want[k] {
				m, _ := MetaFor(k)
				dst[k] = KindStatus{Kind: k, Label: m.Label, Category: m.Category}
			}
		}
		return
	}
	m, _ := s.s3.Status(ctx)
	for _, k := range []string{KindS3BigRun, KindS3EggstraWork, KindS3Challenge} {
		if want[k] {
			dst[k] = m[k]
		}
	}
}

func (s *Service) collectMKStatus(ctx context.Context, kind string, now time.Time) KindStatus {
	meta, _ := MetaFor(kind)
	c := s.mkClient(kind)
	if !c.Configured() {
		return KindStatus{Kind: kind, Label: meta.Label, Category: meta.Category}
	}
	ks, _ := c.Status(ctx, now)
	return ks
}

func (s *Service) collectArmsStatus(ctx context.Context) KindStatus {
	meta, _ := MetaFor(KindArmsPartyCrash)
	if !s.arms.Configured() {
		return KindStatus{Kind: KindArmsPartyCrash, Label: meta.Label, Category: meta.Category}
	}
	ks, _ := s.arms.Status(ctx)
	return ks
}

func (s *Service) collectSVStatus(ctx context.Context, now time.Time) KindStatus {
	meta, _ := MetaFor(KindSVTeraRaid)
	if !s.bcat.Configured() {
		return KindStatus{Kind: KindSVTeraRaid, Label: meta.Label, Category: meta.Category}
	}
	ks, _ := s.bcat.SVStatus(ctx, now)
	return ks
}

func (s *Service) collectT99Status(ctx context.Context, now time.Time) KindStatus {
	meta, _ := MetaFor(KindT99MaximusCup)
	if !s.bcat.Configured() {
		return KindStatus{Kind: KindT99MaximusCup, Label: meta.Label, Category: meta.Category}
	}
	ks, _ := s.bcat.T99Status(ctx, now)
	return ks
}

// DryRun validates an event payload against its game backend without writing anything.
func (s *Service) DryRun(ctx context.Context, plan publisher.EventPlan) (DryRunResult, error) {
	if err := plan.Validate(); err != nil {
		return DryRunResult{}, err
	}
	switch plan.Kind {
	case KindS3BigRun, KindS3EggstraWork, KindS3Challenge:
		return s.s3.DryRun(ctx, plan)
	case KindMK8Cup:
		return s.mk8.DryRun(ctx, plan)
	case KindMK8DCup:
		return s.mk8d.DryRun(ctx, plan)
	case KindArmsPartyCrash:
		return s.arms.DryRun(ctx, plan)
	case KindSVTeraRaid:
		return s.bcat.SVDryRun(ctx, plan)
	case KindT99MaximusCup:
		return s.bcat.T99DryRun(ctx, plan)
	default:
		return DryRunResult{}, fmt.Errorf("unknown event kind %q", plan.Kind)
	}
}

// Publish commits an approved event definition to its target backend.
func (s *Service) Publish(ctx context.Context, plan publisher.EventPlan) (publisher.Result, error) {
	if err := plan.Validate(); err != nil {
		return publisher.Result{}, err
	}
	var id, title string
	var err error
	switch plan.Kind {
	case KindS3BigRun, KindS3EggstraWork, KindS3Challenge:
		id, title, err = s.s3.Publish(ctx, plan)
	case KindMK8Cup:
		id, title, err = s.mk8.Publish(ctx, plan)
	case KindMK8DCup:
		id, title, err = s.mk8d.Publish(ctx, plan)
	case KindArmsPartyCrash:
		id, title, err = s.arms.Publish(ctx, plan)
	case KindSVTeraRaid:
		id, title, err = s.bcat.SVPublish(ctx, plan)
	case KindT99MaximusCup:
		id, title, err = s.bcat.T99Publish(ctx, plan)
	default:
		return publisher.Result{}, fmt.Errorf("unknown event kind %q", plan.Kind)
	}
	if err != nil {
		return publisher.Result{}, err
	}
	refs := map[string]string{
		"kind":     plan.Kind,
		"event_id": id,
	}
	if title != "" {
		refs["title"] = title
	}
	return publisher.Result{Status: "published", Refs: refs}, nil
}

// Cancel deletes or disables a live or scheduled event on its backend.
func (s *Service) Cancel(ctx context.Context, actor, kind, id string) error {
	if !IsValidKind(kind) {
		return fmt.Errorf("unknown event kind %q", kind)
	}
	id = strings.TrimSpace(id)
	if id == "" && kind != KindSVTeraRaid && kind != KindT99MaximusCup {
		return fmt.Errorf("event id is required")
	}
	var err error
	switch kind {
	case KindS3BigRun, KindS3EggstraWork, KindS3Challenge:
		err = s.s3.Delete(ctx, kind, id)
	case KindMK8Cup:
		err = s.mk8.Delete(ctx, id)
	case KindMK8DCup:
		err = s.mk8d.Delete(ctx, id)
	case KindArmsPartyCrash:
		err = s.arms.Delete(ctx, id)
	case KindSVTeraRaid:
		err = s.bcat.SVDelete(ctx, id)
	case KindT99MaximusCup:
		err = s.bcat.T99Delete(ctx)
	}
	if err != nil {
		return err
	}
	s.log.Info("live event cancelled", "actor", actor, "kind", kind, "event_id", id)
	return nil
}

func normalizeWatchPhase(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "scheduled", "preview":
		return "scheduled"
	case "live":
		return "live"
	case "results", "ended", "closed":
		return "results"
	default:
		return ""
	}
}

type pendingAnnouncement struct {
	key      string
	kind     string
	phase    string
	template string
	facts    publisher.Facts
}

// PollOnce checks all configured kinds and emits templated OpenVerse/News announcements on transitions.
func (s *Service) PollOnce(ctx context.Context, now time.Time) (PollSummary, error) {
	if !now.IsZero() {
		now = now.UTC()
	} else {
		now = s.now()
	}
	summary := PollSummary{CheckedAt: now}
	snap, err := s.snapshotAt(ctx, "all", now)
	if err != nil {
		return summary, err
	}

	s.mu.Lock()
	baselining := !s.state.Baselined
	seen := maps.Clone(s.state.Seen)
	if seen == nil {
		seen = map[string]string{}
	}
	s.mu.Unlock()

	var queue []pendingAnnouncement
	for _, kind := range AllKinds() {
		ks, ok := snap.Kinds[kind]
		if !ok || !ks.Configured {
			continue
		}
		if ks.Error != "" {
			summary.Errors = append(summary.Errors, kind+": "+ks.Error)
			continue
		}
		meta, _ := MetaFor(kind)
		for _, ev := range ks.Events {
			phase := normalizeWatchPhase(ev.Phase)
			if phase == "" {
				continue
			}
			key := kind + ":" + ev.ID
			prev := seen[key]
			if baselining {
				seen[key] = phase
				continue
			}
			tpl := transitionTemplate(prev, phase)
			if tpl == "" {
				seen[key] = phase
				continue
			}
			facts := buildEventFacts(meta, ev, tpl)
			queue = append(queue, pendingAnnouncement{
				key:      key,
				kind:     kind,
				phase:    phase,
				template: tpl,
				facts:    facts,
			})
		}
	}

	if len(queue) > 0 {
		for _, item := range queue {
			if s.pub == nil {
				seen[item.key] = item.phase
				continue
			}
			meta, _ := MetaFor(item.kind)
			comm := s.pub.ResolveCommunity(ctx, publisher.CommunityRef{Name: meta.CommunityFallback}, "Announcements")
			act := publisher.Action{
				Tool:      publisher.ToolPost,
				Category:  meta.Category,
				EventID:   fmt.Sprintf("liveevent:%s:%s", item.key, item.template),
				Community: comm,
				Template:  item.template,
				Facts:     item.facts,
				Discuss:   true,
			}
			out, pErr := s.pub.Submit(ctx, publisher.System("liveevents"), act, false)
			if pErr != nil {
				summary.Errors = append(summary.Errors, item.key+": "+pErr.Error())
				if errors.Is(pErr, publisher.ErrKilled) {
					break
				}
				continue
			}
			seen[item.key] = item.phase
			if out.Mode == "published" && out.Result != nil && out.Result.Status == "published" {
				summary.Posted++
			}
		}
	}

	s.mu.Lock()
	s.state.Seen = seen
	if baselining {
		s.state.Baselined = true
		summary.Baselined = true
	}
	stCopy := watcherState{Baselined: s.state.Baselined, Seen: maps.Clone(s.state.Seen)}
	s.mu.Unlock()

	if s.st != nil {
		if err := s.st.Doc(watcherStateDoc).Save(stCopy); err != nil {
			summary.Errors = append(summary.Errors, "save state: "+err.Error())
		}
	}
	return summary, nil
}

func transitionTemplate(prev, next string) string {
	switch {
	case prev == "" && next == "scheduled":
		return "announced"
	case prev != "live" && next == "live":
		return "started"
	case prev == "live" && next == "results":
		return "result"
	default:
		return ""
	}
}

var (
	rawEventDirRe   = regexp.MustCompile(`(?i)^(?:ev\d+|[0-9a-f]{4,16}|(?:sv|br|ew|ch|t99|mk8d?)[-_][a-z0-9_-]+|[a-z0-9]+_[a-z0-9_]+)$`)
	rawEventLabelRe = regexp.MustCompile(`^#\S+$`)
)

func friendlyKindEventName(meta KindMeta) string {
	switch meta.Label {
	case "Pokémon SV Tera Raid":
		return "Tera Raid Battle"
	case "Tetris 99 Maximus Cup":
		return "Maximus Cup"
	}
	if trimmed := strings.TrimSpace(strings.TrimPrefix(meta.Label, meta.GameName)); trimmed != "" && trimmed != meta.Label {
		return trimmed
	}
	return meta.Label
}

func isRawInternalEventTitle(title string, ev EventSummary) bool {
	if title == "" {
		return true
	}
	if ev.ID != "" && strings.EqualFold(title, strings.TrimSpace(ev.ID)) {
		return true
	}
	for _, k := range []string{"dir", "pack_id", "event_code"} {
		if v := strings.TrimSpace(ev.Extra[k]); v != "" && strings.EqualFold(title, v) {
			return true
		}
	}
	return rawEventDirRe.MatchString(title) || rawEventLabelRe.MatchString(title)
}

func buildEventFacts(meta KindMeta, ev EventSummary, tpl string) publisher.Facts {
	title := strings.TrimSpace(ev.Title)
	if isRawInternalEventTitle(title, ev) {
		title = friendlyKindEventName(meta)
	}
	facts := publisher.Facts{
		"game":  meta.GameName,
		"event": title,
	}
	if ev.Start != nil {
		facts["start"] = ev.Start.UTC().Format("Jan 2 15:04 UTC")
	} else if tpl == "announced" {
		facts["start"] = "soon"
	}
	if ev.End != nil {
		facts["end"] = ev.End.UTC().Format("Jan 2 15:04 UTC")
	}
	if code := ev.Extra["community_code"]; code != "" {
		facts["detail"] = "Tournament code: " + code
	}
	if tpl == "result" {
		if ev.Leader != "" {
			facts["winner"] = ev.Leader
		}
		if sc := ev.Extra["score"]; sc != "" {
			facts["score"] = sc
		} else if ev.TopScore > 0 {
			facts["score"] = fmt.Sprintf("Top score: %d", ev.TopScore)
		}
	}
	return facts
}

// Run polls configured event backends every interval until ctx is cancelled.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	if !s.Enabled() {
		return
	}
	if every <= 0 {
		every = 5 * time.Minute
	}
	s.log.Info("live-events watcher started", "every", every)
	if sum, err := s.PollOnce(ctx, s.now()); err != nil {
		s.log.Warn("live-events initial poll failed", "err", err)
	} else {
		s.log.Info("live-events initial poll complete", "baselined", sum.Baselined, "posted", sum.Posted, "errors", len(sum.Errors))
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if sum, err := s.PollOnce(ctx, now); err != nil {
				s.log.Warn("live-events poll failed", "err", err)
			} else if sum.Posted > 0 || len(sum.Errors) > 0 {
				s.log.Info("live-events poll complete", "posted", sum.Posted, "errors", len(sum.Errors))
			}
		}
	}
}

// CalendarKinds reads the sources that chat cannot obtain from its own
// rotation and tournament feeds. Bound slow sources independently.
func (s *Service) CalendarKinds(ctx context.Context) map[string]KindStatus {
	var wg sync.WaitGroup
	out := map[string]KindStatus{}
	now := s.now()
	var arms, sv, t99 KindStatus
	wg.Go(func() { arms = s.collectArmsStatus(ctx) })
	wg.Go(func() { sv = s.collectSVStatus(ctx, now) })
	wg.Go(func() { t99 = s.collectT99Status(ctx, now) })
	s.collectS3Status(ctx, map[string]bool{KindS3BigRun: true, KindS3EggstraWork: true, KindS3Challenge: true}, out)
	wg.Wait()
	out[KindArmsPartyCrash], out[KindSVTeraRaid], out[KindT99MaximusCup] = arms, sv, t99
	return out
}
