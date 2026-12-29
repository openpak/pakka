// Package eshop watches the OpenPak eShop catalog against upstream homebrew
// releases. When a tracked title's upstream publishes a new release, the
// watcher alerts the staff channel and triggers the sync pipeline
// (hbstore-tools) that builds the new NSP and publishes it through the
// store admin API. When the new version lands in the catalog, the watcher
// posts the standardized public announcement.
//
// Upstream joins mirror hbstore-tools: a title whose distribution source is
// a GitHub release URL tracks that repo directly; the rest join through a
// sources.json-style package->repo map via the hbstore title id scheme.
package eshop

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Title is the catalog subset the watcher reads per eShop title.
type Title struct {
	TitleID      string
	Name         string
	Version      uint32
	VersionLabel string
	RevisedAt    int64
	Changelog    string
	Source       string // distribution.source
	Published    bool
}

// Release is an upstream's latest GitHub release.
type Release struct {
	Tag         string
	PublishedAt string // RFC3339; rolling tags move it
	HTMLURL     string
	Body        string
}

// Catalog lists the store's titles (published and unpublished).
type Catalog interface {
	Titles(ctx context.Context) ([]Title, error)
}

// Releases resolves a repo slug (owner/repo) to its latest release.
// ok=false means the repo publishes no releases; that is not an error.
type Releases interface {
	Latest(ctx context.Context, slug string) (rel Release, ok bool, err error)
}

// Announcer posts a message to a channel.
type Announcer interface {
	Announce(channelID, content string) error
}

// Trigger runs the sync pipeline that builds new NSPs and publishes them
// to the eShop. Implementations are single-flight: overlapping requests
// are refused while a run is in flight or cooling down.
type Trigger interface {
	// Request asks for a sync run for reason. When a run starts, post
	// receives the finish notice; when refused, started is false and note
	// explains why (already running, cooling down).
	Request(reason string, post func(msg string)) (started bool, note string)
	// Status describes the last or current run.
	Status() TriggerStatus
}

// TriggerStatus is one trigger's last known run state.
type TriggerStatus struct {
	Running   bool
	LastStart time.Time
	LastEnd   time.Time
	LastOK    bool
	LastInfo  string
}

// titleState is one watched title's last known state.
type titleState struct {
	version uint32
	label   string
	slug    string // "" = upstream-untracked (4TU-only)
	seen    string // tag@published_at last observed upstream
	shipped string // tag recorded in the catalog source URL
	name    string
	// drift tracks the announced-but-unlanded upstream release for the
	// failed-update alert: tag@published_at, when announced, and whether
	// the failure was already reported.
	drift      string
	driftSince time.Time
	reminded   bool
}

// BehindTitle is one title whose upstream is newer than the store.
type BehindTitle struct {
	Name    string
	Shipped string // "" when the store never shipped an upstream release
	Latest  string
	Served  string // live served label (falls back to Shipped)
}

// Status is the watcher's snapshot for `!pakka eshop`.
type Status struct {
	Watched      int
	Behind       int
	BehindTitles []BehindTitle // capped
	LastPoll     time.Time
	LastErr      string
	CatalogDown  bool
	Trigger      TriggerStatus
	TriggerSet   bool
}

// SetPaused wires the shop's pause flag (staff `shop pause switch`); a paused shop still
// detects and announces but starts no sync run.
func (w *Watcher) SetPaused(f func() bool) { w.pausedFn = f }

func (w *Watcher) isPaused() bool { return w.pausedFn != nil && w.pausedFn() }

// RequestSync starts a sync run on staff request. It refuses while paused.
func (w *Watcher) RequestSync(reason string, post func(string)) (bool, string) {
	if w.trigger == nil {
		return false, "no sync command is configured on this Pakka instance"
	}
	if w.isPaused() {
		return false, "syncs are paused (`shop resume switch`)"
	}
	return w.trigger.Request(reason, post)
}

// Watcher polls the catalog and upstream releases, alerting staff on drift
// and announcing landed updates publicly. The first poll only baselines,
// so (re)starts never flood either channel.
type Watcher struct {
	availability map[string]bool
	catalog      Catalog
	releases     Releases
	trigger      Trigger // nil = detect and announce only
	pausedFn     func() bool
	staff        Announcer
	public       Announcer
	staffID      string
	publicID     string
	// byTitle maps hbstore title ids to repo slugs for titles whose
	// catalog source is not a GitHub release URL yet.
	byTitle map[string]string
	log     *slog.Logger

	mu        sync.Mutex
	states    map[string]*titleState
	baselined bool
	lastPoll  time.Time
	lastErr   string
	down      bool
	// stuckAfter is how long a drift may go unlanded before it counts
	// as failed (six hourly sync chances by default).
	stuckAfter time.Duration
	// retryBackoff sleeps between transient catalog-fetch failures within a
	// single poll so brief container restarts do not trigger false outages.
	retryBackoff []time.Duration
}

// New builds the watcher; sources maps 4TU package names to repo slugs and
// may be nil for catalog-derived tracking only.
func New(catalog Catalog, releases Releases, trigger Trigger, staff, public Announcer, staffID, publicID string, sources map[string]string, log *slog.Logger) *Watcher {
	byTitle := map[string]string{}
	for pkg, slug := range sources {
		byTitle[TitleID(pkg)] = slug
	}
	return &Watcher{
		catalog: catalog, releases: releases, trigger: trigger,
		staff: staff, public: public, staffID: staffID, publicID: publicID,
		byTitle: byTitle, log: log, states: map[string]*titleState{},
		stuckAfter:   6 * time.Hour,
		retryBackoff: []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 15 * time.Second},
	}
}

// Run polls every interval until ctx ends.
func (w *Watcher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	w.RunOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// fetchTitles reads the catalog, retrying transient failures according to
// retryBackoff so brief upstream restarts do not fire false outage alerts.
func (w *Watcher) fetchTitles(ctx context.Context) ([]Title, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		titles, err := w.catalog.Titles(ctx)
		if err == nil {
			return titles, nil
		}
		lastErr = err
		if ctx.Err() != nil || attempt >= len(w.retryBackoff) {
			return nil, lastErr
		}
		w.log.Warn("eshop watch: catalog fetch failed, retrying",
			"attempt", attempt+1, "delay", w.retryBackoff[attempt], "err", err)
		timer := time.NewTimer(w.retryBackoff[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// RunOnce performs a single poll (used by tests and the run loop).
func (w *Watcher) RunOnce(ctx context.Context) {
	titles, err := w.fetchTitles(ctx)
	w.mu.Lock()
	baselined := w.baselined
	w.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		w.lastErr = err.Error()
		wasDown := w.down
		w.down = true
		w.mu.Unlock()
		w.log.Error("eshop watch: catalog fetch failed", "err", err)
		if !wasDown {
			w.postStaff(fmt.Sprintf("[Switch - eshop] catalog unreachable: %s", err))
		}
		return
	}
	w.mu.Lock()
	wasDown := w.down
	w.down = false
	w.lastErr = ""
	w.availability = make(map[string]bool, len(titles))
	for _, t := range titles {
		key := strings.ToLower(strings.TrimSpace(t.Name))
		w.availability[key] = w.availability[key] || t.Published
	}
	w.lastPoll = time.Now()
	w.mu.Unlock()
	if wasDown {
		w.postStaff("[Switch - eshop] catalog reachable again.")
	}
	var landed []landedUpdate
	var fresh []Title
	for _, t := range titles {
		if !t.Published {
			continue
		}
		lu, ok, isNew := w.checkTitle(ctx, t, baselined)
		if ok {
			landed = append(landed, lu)
		}
		if isNew {
			fresh = append(fresh, t)
		}
	}
	// One public post per poll per kind: a single update keeps its own
	// announcement, several land as one digest listing; same for new titles.
	switch len(landed) {
	case 0:
	case 1:
		w.postPublic(announceUpdate(landed[0].title))
	default:
		w.postPublic(announceDigest(landed))
	}
	switch len(fresh) {
	case 0:
	case 1:
		w.postPublic(announceNew(fresh[0]))
	default:
		w.postPublic(announceNewDigest(fresh))
	}
	w.mu.Lock()
	w.baselined = true
	w.mu.Unlock()
}

// landedUpdate is one title whose served version increased this poll.
type landedUpdate struct {
	title     Title
	prevLabel string
}

// checkTitle handles one published title: landed-version detection first
// (any source; the caller batches the public post), then upstream drift
// (tracked titles only). It reports a landed update for the digest and
// whether the title is newly seen (for the new-arrivals post).
func (w *Watcher) checkTitle(ctx context.Context, t Title, baselined bool) (landedUpdate, bool, bool) {
	slug, shipped, _ := ParseReleaseSource(t.Source)
	if slug == "" {
		w.mu.Lock()
		slug = w.byTitle[strings.ToLower(t.TitleID)]
		w.mu.Unlock()
	}
	w.mu.Lock()
	st, seen := w.states[strings.ToLower(t.TitleID)]
	if st == nil {
		st = &titleState{}
		w.states[strings.ToLower(t.TitleID)] = st
	}
	prevVersion, prevLabel, prevSeen := st.version, st.label, st.seen
	st.version, st.label, st.slug, st.shipped, st.name = t.Version, t.VersionLabel, slug, shipped, t.Name
	w.mu.Unlock()

	var landed landedUpdate
	isLanded, isNew := false, false
	if !baselined || !seen {
		if baselined && !seen {
			isNew = true
			w.postStaff(fmt.Sprintf("[Switch - eshop] **%s** is new on the eShop (%s).", t.Name, displayLabel(t.VersionLabel)))
		}
		// Newly seen titles still record upstream state below without alerting.
	} else if t.Version > prevVersion {
		landed, isLanded = landedUpdate{title: t, prevLabel: prevLabel}, true
		w.postStaff(fmt.Sprintf("[Switch - eshop] **%s** %s → **%s** landed on the eShop (announced in #announcements).",
			t.Name, displayLabel(prevLabel), t.VersionLabel))
		// A landing resolves any tracked drift: the store moved, so the
		// awaited release is no longer outstanding. The source URL the
		// stuck check compares against is only rewritten on some sync
		// paths, so it cannot be the clearing signal on its own.
		w.mu.Lock()
		st.drift, st.reminded = "", false
		w.mu.Unlock()
	}
	if slug == "" {
		return landed, isLanded, isNew
	}
	rel, ok, err := w.releases.Latest(ctx, slug)
	if err != nil {
		w.log.Error("eshop watch: release lookup failed", "slug", slug, "err", err)
		return landed, isLanded, isNew
	}
	if !ok {
		return landed, isLanded, isNew
	}
	current := rel.Tag + "@" + rel.PublishedAt
	w.mu.Lock()
	st.seen = current
	w.mu.Unlock()
	if !baselined || !seen {
		return landed, isLanded, isNew
	}
	if isLanded {
		// Release and landing arrived in the same poll: the landed note
		// above already covers it, so no drift alert and no stuck
		// tracking. A rebuild landing without the awaited release stays
		// visible in the `!pakka eshop` behind list instead.
		return landed, isLanded, isNew
	}
	if msg := w.checkStuck(t, st, shipped); msg != "" {
		w.postStaff(msg)
	}
	if current == prevSeen {
		return landed, isLanded, isNew
	}
	// A new upstream release (moved tag or moved rolling-tag date).
	// The served version comes from the catalog's live label: the source
	// URL lags it on sync paths that never rewrite distribution.source.
	served := t.VersionLabel
	if served == "" {
		served = shipped
	}
	if served == "" {
		served = "a 4TU build"
	}
	syncNote := "no sync command configured — the hourly sync will pick it up"
	if w.trigger != nil && w.isPaused() {
		syncNote = "syncs are paused (`!pakka shop resume switch`)"
	} else if w.trigger != nil {
		reason := fmt.Sprintf("%s: %s -> %s", t.Name, served, rel.Tag)
		if started, note := w.trigger.Request(reason, w.postStaff); started {
			syncNote = "sync started"
		} else {
			syncNote = note
		}
	}
	w.postStaff(fmt.Sprintf("[Switch - eshop] **%s** has a new upstream release **%s** (`%s`); store serves %s. %s.",
		t.Name, rel.Tag, slug, served, syncNote))
	w.mu.Lock()
	st.drift, st.driftSince, st.reminded = current, time.Now(), false
	w.mu.Unlock()
	return landed, isLanded, isNew
}

// checkStuck reports a drifted title whose update never lands: the
// upstream release was announced, the grace period passed, and the store
// still serves an older tag. Fires once per drift tag; landing or a newer
// release re-arms it. It returns the staff message, posted by the caller
// outside the lock.
func (w *Watcher) checkStuck(t Title, st *titleState, shipped string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if st.drift == "" || st.reminded {
		return ""
	}
	if shipped != "" && shipped == seenTag(st.drift) {
		st.drift, st.reminded = "", false
		return ""
	}
	if time.Since(st.driftSince) < w.stuckAfter {
		return ""
	}
	st.reminded = true
	served := t.VersionLabel
	if served == "" {
		served = shipped
	}
	if served == "" {
		served = "a 4TU build"
	}
	return fmt.Sprintf("[Switch - eshop] **%s** failed to update to **%s** — store still serves %s. Check the sync log.",
		t.Name, seenTag(st.drift), served)
}

// Snapshot returns the watch state for `!pakka eshop`; safe for concurrent use.
func (w *Watcher) Snapshot() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	snap := Status{
		LastPoll: w.lastPoll, LastErr: w.lastErr, CatalogDown: w.down,
		TriggerSet: w.trigger != nil,
	}
	if w.trigger != nil {
		snap.Trigger = w.trigger.Status()
	}
	for _, st := range w.states {
		if st.slug == "" {
			continue
		}
		snap.Watched++
	}
	behind := w.behindLocked()
	snap.Behind = len(behind)
	if len(behind) > 10 {
		behind = behind[:10]
	}
	snap.BehindTitles = behind
	return snap
}

// behindLocked lists tracked titles whose upstream is newer than the
// store, by name. Behind unless the store serves the latest release: the
// served label is the live signal, the source tag the durable one. The
// caller holds w.mu.
func (w *Watcher) behindLocked() []BehindTitle {
	var out []BehindTitle
	for _, st := range w.states {
		if st.slug == "" {
			continue
		}
		latest := seenTag(st.seen)
		if st.seen == "" || latest == st.shipped || latest == st.label {
			continue
		}
		served := st.label
		if served == "" {
			served = st.shipped
		}
		out = append(out, BehindTitle{Name: st.name, Shipped: st.shipped, Latest: latest, Served: served})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// DigestOnce posts one staff digest of titles behind upstream; silent when
// none are behind.
func (w *Watcher) DigestOnce() {
	w.mu.Lock()
	behind := w.behindLocked()
	w.mu.Unlock()
	if len(behind) == 0 {
		return
	}
	w.postStaff(renderBehindDigest(behind))
}

// RunDigest posts the behind digest every interval until ctx ends. The
// first digest fires after one interval, never immediately: the behind
// list is one `!pakka eshop` away at any time.
func (w *Watcher) RunDigest(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 168 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.DigestOnce()
		}
	}
}

// renderBehindDigest renders one staff post listing every behind title.
func renderBehindDigest(behind []BehindTitle) string {
	head := fmt.Sprintf("[Switch - eshop] **%d titles behind upstream** (eShop digest):", len(behind))
	lines := make([]string, 0, len(behind))
	for _, b := range behind {
		lines = append(lines, fmt.Sprintf("**%s**: serves %s, upstream has %s", b.Name, displayLabel(b.Served), b.Latest))
	}
	return cappedList(head, lines)
}

// seenTag splits the tag off a tag@published_at marker. Tags never carry
// @, so the last one is the separator.
func seenTag(seen string) string {
	if i := strings.LastIndexByte(seen, '@'); i >= 0 {
		return seen[:i]
	}
	return seen
}

func (w *Watcher) postStaff(msg string) {
	if w.staffID == "" {
		return
	}
	if err := w.staff.Announce(w.staffID, msg); err != nil {
		w.log.Error("eshop watch: staff announce failed", "err", err)
	}
}

func (w *Watcher) postPublic(msg string) {
	if w.publicID == "" {
		return
	}
	if err := w.public.Announce(w.publicID, msg); err != nil {
		w.log.Error("eshop watch: public announce failed", "err", err)
	}
}

func displayLabel(label string) string {
	if label == "" {
		return "a new version"
	}
	return label
}

// announceUpdate renders the #news article post for a landed eShop update.
func announceUpdate(t Title) string {
	label := displayLabel(t.VersionLabel)
	var sb strings.Builder
	fmt.Fprintf(&sb, "## ⬆️ eShop Update: %s (%s)\n\n**%s** has been updated to **%s** on the OpenPak eShop. Update from the eShop to play the latest version.",
		t.Name, label, t.Name, label)
	if excerpt := ChangelogExcerpt(t.Changelog); excerpt != "" {
		fmt.Fprintf(&sb, "\n\n### What's new\n> %s", excerpt)
	}
	return sb.String()
}

// digestMaxLen caps multi-item posts under Discord's message limit.
const digestMaxLen = 1900

// cappedList renders one post: a head block plus "- item" lines, capped so
// the overflow counts as one closing line, never a second post.
func cappedList(head string, lines []string) string {
	var sb strings.Builder
	sb.WriteString(head)
	shown := 0
	for _, item := range lines {
		line := "\n- " + item
		if sb.Len()+len(line) > digestMaxLen {
			break
		}
		sb.WriteString(line)
		shown++
	}
	if left := len(lines) - shown; left > 0 {
		fmt.Fprintf(&sb, "\n…and %d more.", left)
	}
	return sb.String()
}

// announceDigest renders one #news digest post listing every title that landed
// this poll.
func announceDigest(landed []landedUpdate) string {
	head := fmt.Sprintf("## ⬆️ OpenPak eShop: %d Homebrew Updates\n\nNew updates are available now on the OpenPak eShop. Update from the eShop to play the latest versions.\n\n### Updated titles", len(landed))
	lines := make([]string, 0, len(landed))
	for _, lu := range landed {
		lines = append(lines, fmt.Sprintf("**%s** → **%s**", lu.title.Name, displayLabel(lu.title.VersionLabel)))
	}
	return cappedList(head, lines)
}

// announceNew renders the #news article post for a brand-new eShop title.
func announceNew(t Title) string {
	label := displayLabel(t.VersionLabel)
	var sb strings.Builder
	fmt.Fprintf(&sb, "## 🆕 New on OpenPak eShop: %s (%s)\n\n**%s** (**%s**) is now available on the OpenPak eShop. Find it in the eShop and give it a try.",
		t.Name, label, t.Name, label)
	if excerpt := ChangelogExcerpt(t.Changelog); excerpt != "" {
		fmt.Fprintf(&sb, "\n\n### Overview\n> %s", excerpt)
	}
	return sb.String()
}

// announceNewDigest renders one #news digest post listing every title that
// arrived this poll.
func announceNewDigest(fresh []Title) string {
	head := fmt.Sprintf("## 🆕 OpenPak eShop: %d New Homebrew Releases\n\nFresh titles just joined the OpenPak eShop. Find them in the eShop and give them a try.\n\n### New arrivals", len(fresh))
	lines := make([]string, 0, len(fresh))
	for _, t := range fresh {
		lines = append(lines, fmt.Sprintf("**%s** (%s)", t.Name, displayLabel(t.VersionLabel)))
	}
	return cappedList(head, lines)
}

var (
	changelogHexTitleRe = regexp.MustCompile(`(?i)\b(?:0100|000500|000400|01fe)[0-9a-f]{10,12}\b`)
	changelogJargonRe   = regexp.MustCompile(`(?i)\b(?:nex|npln|bcat|boss|datastore|playlog|switch-nexd|nx-baas|bcatserve|nn-account|shop-core|4tu|ryujinx|citron|cemu|dolphin|eden)\b`)
	changelogMDLinkRe   = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)]+)\)`)
	changelogBareURLRe  = regexp.MustCompile(`(?i)^https?://\S+$`)
	changelogRuleRe     = regexp.MustCompile(`^[-*_=\s]{3,}$`)
)

// ChangelogExcerpt takes the first player-facing line of the changelog,
// skipping markdown headings, rules, raw hex title IDs, and internal jargon so
// broken snippets like "### Added" are never posted to public channels.
func ChangelogExcerpt(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "<!--") || strings.HasPrefix(line, "![") {
			continue
		}
		if changelogRuleRe.MatchString(line) {
			continue
		}
		// Strip markdown bullet prefixes ("- ", "* ", "• ").
		for _, pfx := range []string{"- ", "* ", "• "} {
			if strings.HasPrefix(line, pfx) {
				line = strings.TrimSpace(strings.TrimPrefix(line, pfx))
				break
			}
		}
		line = changelogMDLinkRe.ReplaceAllString(line, "$1")
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || changelogBareURLRe.MatchString(line) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "**full changelog**") || strings.HasPrefix(strings.ToLower(line), "full changelog") {
			continue
		}
		if changelogHexTitleRe.MatchString(line) || changelogJargonRe.MatchString(line) {
			continue
		}
		runes := []rune(line)
		if len(runes) > 300 {
			return string(runes[:300]) + "…"
		}
		return line
	}
	return ""
}

// TitleID recomputes hbstore-tools' stable title id for a package name
// (or "gh:owner/repo…" key): 01fe + sha1 hex [:9] + 000.
func TitleID(name string) string {
	sum := sha1.Sum([]byte(name))
	return fmt.Sprintf("01fe%x000", sum)[:13] + "000"
}

var releaseURL = regexp.MustCompile(`^https?://(?:www\.)?github\.com/([^/]+/[^/]+)/releases/tag/([^/]+?)/?$`)

// ParseReleaseSource reads a catalog distribution source: a GitHub release
// URL yields its repo slug and shipped tag; anything else is untracked.
func ParseReleaseSource(src string) (slug, tag string, ok bool) {
	m := releaseURL.FindStringSubmatch(strings.TrimSpace(src))
	if m == nil {
		return "", "", false
	}
	repo := strings.TrimSuffix(m[1], ".git")
	if !strings.Contains(repo, "/") || strings.ContainsAny(repo, " \t") {
		return "", "", false
	}
	return strings.ToLower(repo), m[2], true
}

var slugShape = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// ParseSources reads a sources.json-style package->slug map: inline JSON,
// or @path to read the file. Malformed slugs are dropped.
func ParseSources(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	if path, ok := strings.CutPrefix(raw, "@"); ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		raw = string(b)
	}
	var in map[string]string
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for pkg, slug := range in {
		slug = strings.TrimSpace(slug)
		if pkg == "" || !slugShape.MatchString(slug) {
			continue
		}
		out[pkg] = strings.ToLower(slug)
	}
	return out, nil
}

// Unavailable reports only known catalog entries. Missing names are inconclusive.
func (w *Watcher) Unavailable(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.down || time.Since(w.lastPoll) > time.Hour {
		return false
	}
	available, known := w.availability[name]
	if known && !available {
		return true
	}
	for _, v := range w.behindLocked() {
		if strings.EqualFold(name, v.Name) {
			return true
		}
	}
	return false
}

const switchCatalog = "https://openpak.org/eshop"

// Keep the slug in sync with the website's /eshop handler.
func appLink(id string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(id))))
	return fmt.Sprintf("%s?app=%x", switchCatalog, sum[:12])
}

// UpdateAnnouncement renders Community updates from filtered catalogue facts.
// Existing Discord templates keep their original wording and size limits.
func UpdateAnnouncement(titles []Title) string {
	switch len(titles) {
	case 0:
		return ""
	case 1:
		t := titles[0]
		return announceUpdate(t) + "\n\n[View this Switch app](" + appLink(t.TitleID) + ")"
	}
	head := fmt.Sprintf("## ⬆️ OpenPak eShop: %d Homebrew Updates\n\nNew updates are available now on the OpenPak eShop. Open the eShop on your Switch to update these apps.", len(titles))
	lines := make([]string, 0, len(titles))
	for _, t := range titles {
		line := fmt.Sprintf("[%s](%s) → **%s**", t.Name, appLink(t.TitleID), displayLabel(t.VersionLabel))
		if t.Changelog != "" {
			line += " — " + t.Changelog
		}
		lines = append(lines, line)
	}
	return cappedList(head, lines) + "\n\n[Browse the Switch catalogue](" + switchCatalog + ")"
}
