// SPDX-License-Identifier: AGPL-3.0-only

package helpforum

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pakka/internal/agy"
	"pakka/internal/investigate"
	"pakka/internal/privacy"
)

//go:embed catalog_data.json
var catalogJSON []byte

// LocalizedContent holds a single language's title and bullet steps.
type LocalizedContent struct {
	Title string   `json:"title"`
	Steps []string `json:"steps"`
}

// CatalogEntry is one built-in recurring problem (optionally paired with a Video Guide).
type CatalogEntry struct {
	Key           string                      `json:"key"`
	GuideSlug     string                      `json:"guide_slug"`
	Tag           string                      `json:"tag"`
	ErrorCodes    []string                    `json:"error_codes"`
	ExactPhrases  []string                    `json:"exact_phrases"`
	KeywordGroups [][]string                  `json:"keyword_groups"`
	Locales       map[string]LocalizedContent `json:"locales"`
}

// ReportedProblem is a new reusable troubleshooting problem or reported issue
// proposed by triage or staff to be published across all Community Help forum languages.
type ReportedProblem struct {
	Slug      string   `json:"slug"`
	Tag       string   `json:"tag"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	GuideSlug string   `json:"guide_slug,omitempty"`
	Keywords  []string `json:"keywords,omitempty"`
}

// DynamicEntry is a Help forum problem indexed from live chat posts or newly published reports.
type DynamicEntry struct {
	Key        string
	Tag        string
	GuideSlug  string
	ErrorCodes []string
	Keywords   []string
	Titles     map[string]string // lang -> title
	Bodies     map[string]string // lang -> body
	PostIDs    map[string]int64  // lang -> post ID
}

// MatchResult describes a zero-token deterministic match for a Discord help question.
type MatchResult struct {
	Key       string
	Title     string
	Tag       string
	GuideSlug string
	Lang      string
	Channel   string
	PostID    int64
	VideoURL  string
	AppGuide  string
	AppForum  string
	Source    string // "catalog" | "forum"
}

// SyncReport summarizes one Help forum sync pass.
type SyncReport struct {
	Channels  int
	Created   int
	Updated   int
	Unchanged int
	Errors    int
	Dynamic   int
}

// PublishResult describes the outcome of publishing a reported problem across languages.
type PublishResult struct {
	Key         string
	Created     int
	Updated     int
	Skipped     bool
	PostIDs     map[string]int64 // lang -> post ID
	ChannelLink string           // deep link for preferred language
}

// Stats exposes runtime counters for `!pakka help-forum status`.
type Stats struct {
	CatalogCount   int
	DynamicCount   int
	SyncedChannels []string
	SyncedPosts    int
	FastPathHits   int64
	PublishedCount int64
	LastSync       time.Time
	AutoAdd        bool
	BackendEnabled bool
}

// Options configures a Help forum Service.
type Options struct {
	Backend      Backend
	MediaBaseURL string
	AutoAdd      bool
	Redactor     func(string) string
	Log          *slog.Logger
}

// Service manages the built-in 11-language Video Guide + Help Forum catalog,
// syncs entries into openpak-chat, provides zero-token Discord help matching,
// and publishes newly reported problems across all Community Help forum languages.
type Service struct {
	backend   Backend
	mediaBase string
	autoAdd   bool
	redact    func(string) string
	log       *slog.Logger

	catalog      []CatalogEntry
	catalogByKey map[string]*CatalogEntry

	mu             sync.RWMutex
	activeChannels []string
	remoteByKey    map[string]map[string]RemoteEntry // key -> channel -> entry
	dynamicByKey   map[string]*DynamicEntry          // key -> dynamic topic
	lastSync       time.Time

	fastHits  atomic.Int64
	published atomic.Int64
}

var (
	errorCodeRE = regexp.MustCompile(`\b\d{4}-\d{4}\b`)
	slugCleanRE = regexp.MustCompile(`[^a-z0-9]+`)
	allowedTags = map[string]string{
		"setup":       "Setup",
		"switch":      "Switch",
		"wii u / 3ds": "Wii U / 3DS",
		"wiiu":        "Wii U / 3DS",
		"3ds":         "Wii U / 3DS",
		"emulator":    "Emulator",
		"account":     "Account",
		"other":       "Other",
	}
	// Banned internal protocol/service/retired-emulator terms that must never
	// appear in player-facing Help Forum posts.
	bannedPlayerTermsRE = regexp.MustCompile(`(?i)\b(NEX|NPLN|BCAT|BOSS|Pia|TURN|STUN|DataStore|PlayLog|webview|Demonware|PlayFab|EOS|UGS|GameSpy|NATNEG|SAKE|NAS|NASC|NNCS|BAAS|Penne|Lhub|ovln|dns_mitm|ssl_mitm|switch-nexd|nx-baas|bcatserve|nn-account|nn-nncs|nx-pctl|shop-core|Ryujinx|Citron|Cemu|Dolphin|Eden)\b`)
	followUpMarkers     = []string{
		"already tried", "tried that", "already watched", "already followed",
		"still stuck", "still not working", "still broken", "still getting",
		"didn't work", "didnt work", "doesn't work", "doesnt work", "not working after",
		"ja tentei", "já tentei", "nao funcionou", "não funcionou", "ainda nao", "ainda não", "ja fiz isso", "já fiz isso",
		"ya probe", "ya probé", "no funciono", "no funcionó", "sigue sin", "ya lo intente", "ya lo intenté",
		"schon probiert", "funktioniert immer noch nicht",
		"deja essaye", "déjà essayé", "ne marche toujours pas",
		"gia provato", "già provato", "non funziona ancora",
		"уже пробовал", "не помогло", "всё ещё не работает",
	}
	chatterOnly = map[string]bool{
		"thanks": true, "thank you": true, "thx": true, "ty": true, "ok": true, "okay": true,
		"got it": true, "worked": true, "fixed": true, "obrigado": true, "obrigada": true, "valeu": true,
		"gracias": true, "danke": true, "merci": true, "grazie": true, "спасибо": true,
		"hello": true, "hi": true, "hey": true, "ola": true, "hola": true,
	}
)

// New constructs a Help forum Service with the embedded 11-language catalog.
func New(opts Options) (*Service, error) {
	var catalog []CatalogEntry
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		return nil, fmt.Errorf("parse embedded helpforum catalog: %w", err)
	}
	byKey := make(map[string]*CatalogEntry, len(catalog))
	for i := range catalog {
		byKey[catalog[i].Key] = &catalog[i]
	}
	mediaBase := strings.TrimRight(strings.TrimSpace(opts.MediaBaseURL), "/")
	if mediaBase == "" {
		mediaBase = DefaultMediaBaseURL
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Service{
		backend:      opts.Backend,
		mediaBase:    mediaBase,
		autoAdd:      opts.AutoAdd,
		redact:       opts.Redactor,
		log:          opts.Log,
		catalog:      catalog,
		catalogByKey: byKey,
		remoteByKey:  map[string]map[string]RemoteEntry{},
		dynamicByKey: map[string]*DynamicEntry{},
	}, nil
}

// Catalog returns a copy of the built-in catalog entries.
func (s *Service) Catalog() []CatalogEntry {
	if s == nil {
		return nil
	}
	out := make([]CatalogEntry, len(s.catalog))
	copy(out, s.catalog)
	return out
}

// AutoAddEnabled reports whether newly reported problems should be published to the Help forum.
func (s *Service) AutoAddEnabled() bool {
	return s != nil && s.autoAdd && s.backend != nil
}

// Run performs an initial sync on startup (retrying briefly if chat is still starting)
// and periodically re-syncs the Help forum index until ctx is canceled.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if s == nil || s.backend == nil {
		return
	}
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	backoff := 3 * time.Second
	for attempt := 0; attempt < 5; attempt++ {
		if ctx.Err() != nil {
			return
		}
		rep, err := s.Sync(ctx)
		if err == nil {
			s.log.Info("help forum synced",
				"channels", rep.Channels, "created", rep.Created, "updated", rep.Updated,
				"unchanged", rep.Unchanged, "dynamic", rep.Dynamic, "errors", rep.Errors)
			break
		}
		s.log.Warn("help forum initial sync failed; retrying", "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff *= 2
		}
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rep, err := s.Sync(ctx)
			if err != nil {
				s.log.Warn("help forum periodic sync failed", "err", err)
				continue
			}
			if rep.Created > 0 || rep.Updated > 0 || rep.Errors > 0 {
				s.log.Info("help forum periodic sync completed",
					"channels", rep.Channels, "created", rep.Created, "updated", rep.Updated,
					"dynamic", rep.Dynamic, "errors", rep.Errors)
			}
		}
	}
}

// Sync fetches live Help forum channels and posts from openpak-chat, seeds or
// updates all built-in catalog entries across every active language channel,
// and refreshes the in-memory index of post IDs and dynamic reported entries.
func (s *Service) Sync(ctx context.Context) (SyncReport, error) {
	if s == nil || s.backend == nil {
		return SyncReport{}, fmt.Errorf("help forum sync backend not configured")
	}
	list, err := s.backend.List(ctx, "", 500)
	if err != nil {
		return SyncReport{}, err
	}

	rep := SyncReport{Channels: len(list.Channels)}
	remote := map[string]map[string]RemoteEntry{}
	for _, e := range list.Entries {
		if e.Key == "" {
			continue
		}
		if remote[e.Key] == nil {
			remote[e.Key] = map[string]RemoteEntry{}
		}
		remote[e.Key][e.Channel] = e
	}

	for _, ch := range list.Channels {
		langMeta, ok := LanguageForChannel(ch)
		if !ok {
			continue
		}
		for i := range s.catalog {
			entry := &s.catalog[i]
			body := s.FormatCatalogPost(entry, langMeta.Code)
			if body == "" {
				continue
			}
			if existing, ok := remote[entry.Key][ch]; ok && strings.TrimSpace(existing.Body) == body && existing.Pinned {
				rep.Unchanged++
				continue
			}
			res, err := s.backend.Upsert(ctx, UpsertRequest{
				Channel: ch,
				Key:     entry.Key,
				Body:    body,
				Pin:     true,
			})
			if err != nil {
				rep.Errors++
				s.log.Warn("help forum upsert failed", "channel", ch, "key", entry.Key, "err", err)
				continue
			}
			if res.Created {
				rep.Created++
			} else {
				rep.Updated++
			}
			if remote[entry.Key] == nil {
				remote[entry.Key] = map[string]RemoteEntry{}
			}
			remote[entry.Key][ch] = RemoteEntry{
				ID:       res.ID,
				Channel:  ch,
				Key:      entry.Key,
				Body:     body,
				Pinned:   true,
				Official: true,
			}
		}
	}

	// Index dynamic entries (non-catalog entries in chat, e.g. reported-* or staff-*).
	dynamic := map[string]*DynamicEntry{}
	for _, e := range list.Entries {
		if e.Key != "" && s.catalogByKey[e.Key] != nil {
			continue
		}
		if !e.Official && e.Key == "" {
			continue
		}
		key := e.Key
		if key == "" {
			key = fmt.Sprintf("post-%d", e.ID)
		}
		langMeta, ok := LanguageForChannel(e.Channel)
		if !ok {
			continue
		}
		dyn := dynamic[key]
		if dyn == nil {
			dyn = &DynamicEntry{
				Key:     key,
				Titles:  map[string]string{},
				Bodies:  map[string]string{},
				PostIDs: map[string]int64{},
			}
			dynamic[key] = dyn
		}
		tag, title, body := parseForumPost(e.Body)
		if dyn.Tag == "" && tag != "" {
			dyn.Tag = tag
		}
		dyn.Titles[langMeta.Code] = title
		dyn.Bodies[langMeta.Code] = body
		dyn.PostIDs[langMeta.Code] = e.ID
		dyn.ErrorCodes = mergeUnique(dyn.ErrorCodes, extractErrorCodes(e.Body))
		if langMeta.Code == "en" || len(dyn.Keywords) == 0 {
			dyn.Keywords = mergeUnique(dyn.Keywords, extractTopicKeywords(title))
		}
	}
	rep.Dynamic = len(dynamic)

	s.mu.Lock()
	s.activeChannels = append([]string(nil), list.Channels...)
	s.remoteByKey = remote
	// Merge with any in-memory dynamic entries just published before the list.
	for k, prev := range s.dynamicByKey {
		if _, exists := dynamic[k]; !exists {
			dynamic[k] = prev
		} else {
			dynamic[k].Keywords = mergeUnique(dynamic[k].Keywords, prev.Keywords)
			if dynamic[k].GuideSlug == "" {
				dynamic[k].GuideSlug = prev.GuideSlug
			}
		}
	}
	s.dynamicByKey = dynamic
	s.lastSync = time.Now().UTC()
	s.mu.Unlock()
	return rep, nil
}

// FormatCatalogPost builds the markdown body stored in openpak-chat's Help forum.
func (s *Service) FormatCatalogPost(entry *CatalogEntry, lang string) string {
	if entry == nil {
		return ""
	}
	l := LookupLang(lang)
	loc, ok := entry.Locales[l.Code]
	if !ok {
		loc = entry.Locales["en"]
	}
	if strings.TrimSpace(loc.Title) == "" {
		return ""
	}
	var sb strings.Builder
	tag := normalizeTag(entry.Tag)
	fmt.Fprintf(&sb, "**[%s] %s**\n\n", tag, strings.TrimSpace(loc.Title))
	for i, step := range loc.Steps {
		step = strings.TrimSpace(step)
		if step == "" {
			continue
		}
		if i == 0 {
			sb.WriteString(step)
			sb.WriteString("\n")
		} else {
			if i == 1 {
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "• %s\n", step)
		}
	}
	if entry.GuideSlug != "" {
		videoURL := VideoURL(s.mediaBase, l.Code, entry.GuideSlug)
		appGuide := AppGuideLink(entry.GuideSlug)
		sb.WriteString("\n")
		if l.VideoNoteForRU != "" {
			fmt.Fprintf(&sb, "🎬 **%s** %s: %s · %s", l.VideoLabel, l.VideoNoteForRU, appGuide, videoURL)
		} else {
			fmt.Fprintf(&sb, "🎬 **%s**: %s · %s", l.VideoLabel, appGuide, videoURL)
		}
	}
	return strings.TrimSpace(sb.String())
}

// Match checks a Discord help message against the built-in Video Guide catalog
// and synced/dynamic Help Forum entries without spending any LLM tokens.
func (s *Service) Match(content, channelLang string) (MatchResult, bool) {
	if s == nil {
		return MatchResult{}, false
	}
	trimmed := strings.TrimSpace(content)
	if len(trimmed) < 6 {
		return MatchResult{}, false
	}
	folded := foldText(trimmed)
	if chatterOnly[strings.Trim(folded, " .!?")] {
		return MatchResult{}, false
	}
	// If the player says they already tried the fix or are still stuck, skip
	// the fast path so Neon (or staff) can actually troubleshoot their follow-up.
	for _, marker := range followUpMarkers {
		if strings.Contains(folded, foldText(marker)) {
			return MatchResult{}, false
		}
	}

	lang := DetectMessageLang(trimmed, channelLang)
	codes := extractErrorCodes(trimmed)

	type candidate struct {
		score  int
		result MatchResult
	}
	var best candidate
	ties := 0

	consider := func(score int, res MatchResult) {
		if score <= 0 {
			return
		}
		if score > best.score {
			best = candidate{score: score, result: res}
			ties = 1
		} else if score == best.score {
			ties++
		}
	}

	// 1. Built-in curated catalog entries (15 video guides + core troubleshooting).
	for i := range s.catalog {
		e := &s.catalog[i]
		score := scoreCatalogEntry(e, folded, codes)
		if score <= 0 {
			continue
		}
		consider(score, s.buildCatalogMatch(e, lang))
	}

	// 2. Dynamically added Help Forum entries from previously reported problems.
	s.mu.RLock()
	for _, d := range s.dynamicByKey {
		score := scoreDynamicEntry(d, folded, codes)
		if score <= 0 {
			continue
		}
		consider(score, s.buildDynamicMatchLocked(d, lang))
	}
	s.mu.RUnlock()

	if best.score == 0 || ties != 1 {
		return MatchResult{}, false
	}
	s.fastHits.Add(1)
	return best.result, true
}

func scoreCatalogEntry(e *CatalogEntry, folded string, msgCodes []string) int {
	for _, code := range e.ErrorCodes {
		for _, mc := range msgCodes {
			if strings.EqualFold(code, mc) {
				return 100
			}
		}
	}
	best := 0
	for _, phrase := range e.ExactPhrases {
		fp := foldText(phrase)
		if fp != "" && strings.Contains(folded, fp) {
			s := 60 + min(len(fp), 20)
			if s > best {
				best = s
			}
		}
	}
	if best > 0 {
		return best
	}
	for _, group := range e.KeywordGroups {
		if len(group) == 0 {
			continue
		}
		all := true
		for _, kw := range group {
			if !containsTerm(folded, foldText(kw)) {
				all = false
				break
			}
		}
		if all {
			s := 30 + len(group)*5
			if s > best {
				best = s
			}
		}
	}
	return best
}

func scoreDynamicEntry(d *DynamicEntry, folded string, msgCodes []string) int {
	for _, code := range d.ErrorCodes {
		for _, mc := range msgCodes {
			if strings.EqualFold(code, mc) {
				return 95
			}
		}
	}
	if len(d.Keywords) < 2 {
		return 0
	}
	hits := 0
	for _, kw := range d.Keywords {
		fkw := foldText(kw)
		if len(fkw) < 3 {
			continue
		}
		if containsTerm(folded, fkw) {
			hits++
		}
	}
	// Require strong keyword overlap (at least 3 keywords or >= 75% of >=2 keywords)
	// so dynamically added posts never false-trigger on unrelated messages.
	if hits >= 3 || (len(d.Keywords) >= 2 && hits >= 2 && hits*4 >= len(d.Keywords)*3) {
		return 40 + hits*5
	}
	return 0
}

func (s *Service) buildCatalogMatch(e *CatalogEntry, lang string) MatchResult {
	l := LookupLang(lang)
	loc, ok := e.Locales[l.Code]
	if !ok {
		loc = e.Locales["en"]
	}
	postID := s.postIDFor(e.Key, l.HelpChannel)
	return MatchResult{
		Key:       e.Key,
		Title:     loc.Title,
		Tag:       e.Tag,
		GuideSlug: e.GuideSlug,
		Lang:      l.Code,
		Channel:   l.HelpChannel,
		PostID:    postID,
		VideoURL:  VideoURL(s.mediaBase, l.Code, e.GuideSlug),
		AppGuide:  AppGuideLink(e.GuideSlug),
		AppForum:  AppForumLink(l.HelpChannel, postID),
		Source:    "catalog",
	}
}

func (s *Service) buildDynamicMatchLocked(d *DynamicEntry, lang string) MatchResult {
	l := LookupLang(lang)
	title := d.Titles[l.Code]
	if title == "" {
		title = d.Titles["en"]
	}
	postID := d.PostIDs[l.Code]
	ch := l.HelpChannel
	if postID == 0 && d.PostIDs["en"] > 0 {
		postID = d.PostIDs["en"]
		ch = "help"
	}
	return MatchResult{
		Key:       d.Key,
		Title:     title,
		Tag:       d.Tag,
		GuideSlug: d.GuideSlug,
		Lang:      l.Code,
		Channel:   ch,
		PostID:    postID,
		VideoURL:  VideoURL(s.mediaBase, l.Code, d.GuideSlug),
		AppGuide:  AppGuideLink(d.GuideSlug),
		AppForum:  AppForumLink(ch, postID),
		Source:    "forum",
	}
}

func (s *Service) postIDFor(key, channel string) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if byCh := s.remoteByKey[key]; byCh != nil {
		if e, ok := byCh[channel]; ok && e.ID > 0 {
			return e.ID
		}
	}
	return 0
}

// FormatDiscordReply builds a concise, localized Discord reply pointing the
// player to the Community app Video Guide and Help Forum entry.
func (m MatchResult) FormatDiscordReply() string {
	l := LookupLang(m.Lang)
	var sb strings.Builder
	if m.GuideSlug != "" {
		fmt.Fprintf(&sb, "%s **%s**\n", l.GuideIntro, m.Title)
		if l.VideoNoteForRU != "" {
			fmt.Fprintf(&sb, "🎬 **%s** %s: %s (`%s`)\n", l.VideoLabel, l.VideoNoteForRU, m.VideoURL, m.AppGuide)
		} else {
			fmt.Fprintf(&sb, "🎬 **%s**: %s (`%s`)\n", l.VideoLabel, m.VideoURL, m.AppGuide)
		}
	} else {
		fmt.Fprintf(&sb, "%s **%s**\n", l.ForumOnlyIntro, m.Title)
	}
	fmt.Fprintf(&sb, "💬 **%s** (`#%s`): `%s`\n", l.ForumLabel, m.Channel, m.AppForum)
	fmt.Fprintf(&sb, "📱 %s\n", l.AppHint)
	sb.WriteString(l.StillStuck)
	return sb.String()
}

// Search searches both built-in Video Guides and live Help Forum entries and
// returns a compact JSON string for Neon's `help_forum_search` tool.
func (s *Service) Search(query, lang string) string {
	if s == nil {
		return `{"results":[]}`
	}
	l := LookupLang(lang)
	folded := foldText(query)
	terms := strings.Fields(folded)
	codes := extractErrorCodes(query)

	type hit struct {
		score int
		item  map[string]any
	}
	var hits []hit

	for i := range s.catalog {
		e := &s.catalog[i]
		loc := e.Locales[l.Code]
		if loc.Title == "" {
			loc = e.Locales["en"]
		}
		hay := foldText(e.Key + " " + e.GuideSlug + " " + e.Locales["en"].Title + " " + loc.Title + " " + strings.Join(e.ErrorCodes, " ") + " " + strings.Join(e.ExactPhrases, " "))
		sc := scoreCatalogEntry(e, folded, codes)
		for _, t := range terms {
			if len(t) >= 2 && strings.Contains(hay, t) {
				sc += 10
			}
		}
		if sc == 0 {
			continue
		}
		m := s.buildCatalogMatch(e, l.Code)
		hits = append(hits, hit{
			score: sc,
			item: map[string]any{
				"key":            m.Key,
				"title":          m.Title,
				"tag":            m.Tag,
				"guide_slug":     m.GuideSlug,
				"video_url":      m.VideoURL,
				"app_guide_link": m.AppGuide,
				"forum_channel":  m.Channel,
				"app_forum_link": m.AppForum,
				"post_id":        m.PostID,
			},
		})
	}

	s.mu.RLock()
	for _, d := range s.dynamicByKey {
		title := d.Titles[l.Code]
		if title == "" {
			title = d.Titles["en"]
		}
		hay := foldText(d.Key + " " + d.Titles["en"] + " " + title + " " + strings.Join(d.ErrorCodes, " ") + " " + strings.Join(d.Keywords, " "))
		sc := scoreDynamicEntry(d, folded, codes)
		for _, t := range terms {
			if len(t) >= 2 && strings.Contains(hay, t) {
				sc += 10
			}
		}
		if sc == 0 {
			continue
		}
		m := s.buildDynamicMatchLocked(d, l.Code)
		hits = append(hits, hit{
			score: sc,
			item: map[string]any{
				"key":            m.Key,
				"title":          m.Title,
				"tag":            m.Tag,
				"forum_channel":  m.Channel,
				"app_forum_link": m.AppForum,
				"post_id":        m.PostID,
			},
		})
	}
	s.mu.RUnlock()

	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > 5 {
		hits = hits[:5]
	}
	items := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, h.item)
	}
	raw, _ := json.Marshal(map[string]any{
		"downloads_url": DefaultDownloadsURL,
		"results":       items,
	})
	return string(raw)
}

// PromptGuideSummary returns a compact list of all built-in Video Guides so
// triage prompts can reference them accurately without extra tool calls.
func (s *Service) PromptGuideSummary() string {
	if s == nil {
		return ""
	}
	var sb strings.Builder
	for i := range s.catalog {
		e := &s.catalog[i]
		if e.GuideSlug == "" {
			continue
		}
		fmt.Fprintf(&sb, "- %s: %s (openpak://guides/%s)\n", e.GuideSlug, e.Locales["en"].Title, e.GuideSlug)
	}
	return strings.TrimSpace(sb.String())
}

// PublishReportedProblem publishes a newly reported or resolved problem into
// all active Community Help forum languages, translating once in a single
// compact batch call when translator != nil, and indexes it immediately for
// future zero-token Discord redirects.
func (s *Service) PublishReportedProblem(ctx context.Context, in ReportedProblem, preferredLang string, translator investigate.Model) (PublishResult, error) {
	if s == nil || s.backend == nil {
		return PublishResult{Skipped: true}, fmt.Errorf("help forum backend not configured")
	}
	slug := sanitizeSlug(in.Slug)
	if slug == "" {
		slug = sanitizeSlug(in.Title)
	}
	if len(slug) < 3 {
		return PublishResult{Skipped: true}, fmt.Errorf("invalid forum entry slug")
	}
	key := "reported-" + slug
	if len(key) > 80 {
		key = strings.TrimRight(key[:80], "-")
	}
	tag := normalizeTag(in.Tag)
	title := strings.TrimSpace(privacy.Sanitize(in.Title))
	body := strings.TrimSpace(privacy.Sanitize(in.Body))
	if s.redact != nil {
		title = s.redact(title)
		body = s.redact(body)
	}
	if title == "" || body == "" {
		return PublishResult{Skipped: true}, fmt.Errorf("empty forum entry title or body")
	}
	if len(title) > 140 {
		title = strings.TrimSpace(title[:140])
	}
	if len(body) > 2800 {
		body = strings.TrimSpace(body[:2800])
	}
	if bannedPlayerTermsRE.MatchString(title) || bannedPlayerTermsRE.MatchString(body) {
		return PublishResult{Skipped: true}, fmt.Errorf("forum entry contains internal technical terms")
	}

	// Avoid duplicating a built-in catalog entry that already covers the exact error code.
	codes := extractErrorCodes(title + " " + body + " " + strings.Join(in.Keywords, " "))
	for i := range s.catalog {
		for _, ec := range s.catalog[i].ErrorCodes {
			for _, mc := range codes {
				if strings.EqualFold(ec, mc) {
					l := LookupLang(preferredLang)
					pid := s.postIDFor(s.catalog[i].Key, l.HelpChannel)
					return PublishResult{
						Key:         s.catalog[i].Key,
						Skipped:     true,
						PostIDs:     map[string]int64{l.Code: pid},
						ChannelLink: AppForumLink(l.HelpChannel, pid),
					}, nil
				}
			}
		}
	}

	// Determine active Help forum channels (discover if not synced yet).
	channels := s.activeHelpChannels(ctx)
	if len(channels) == 0 {
		channels = []string{"help"}
	}

	// Translate into all needed non-English languages in ONE single compact call.
	localized := map[string]struct{ Title, Body string }{
		"en": {Title: title, Body: body},
	}
	var needLangs []string
	for _, ch := range channels {
		if lm, ok := LanguageForChannel(ch); ok && lm.Code != "en" {
			needLangs = append(needLangs, lm.Code)
		}
	}
	if translator != nil && len(needLangs) > 0 {
		if tr, err := translateBatch(ctx, translator, title, body, needLangs); err == nil {
			for code, val := range tr {
				tClean := strings.TrimSpace(privacy.Sanitize(val.Title))
				bClean := strings.TrimSpace(privacy.Sanitize(val.Body))
				if s.redact != nil {
					tClean = s.redact(tClean)
					bClean = s.redact(bClean)
				}
				if tClean != "" && bClean != "" && !bannedPlayerTermsRE.MatchString(tClean) && !bannedPlayerTermsRE.MatchString(bClean) {
					localized[code] = struct{ Title, Body string }{Title: tClean, Body: bClean}
				}
			}
		} else {
			s.log.Warn("help forum batch translation failed; falling back to English text", "key", key, "err", err)
		}
	}

	res := PublishResult{
		Key:     key,
		PostIDs: map[string]int64{},
	}
	dyn := &DynamicEntry{
		Key:        key,
		Tag:        tag,
		GuideSlug:  strings.TrimSpace(in.GuideSlug),
		ErrorCodes: codes,
		Keywords:   mergeUnique(normalizeKeywords(in.Keywords), extractTopicKeywords(title)),
		Titles:     map[string]string{},
		Bodies:     map[string]string{},
		PostIDs:    map[string]int64{},
	}

	for _, ch := range channels {
		lm, ok := LanguageForChannel(ch)
		if !ok {
			continue
		}
		loc, ok := localized[lm.Code]
		if !ok {
			loc = localized["en"]
		}
		postBody := formatDynamicPost(tag, loc.Title, loc.Body, dyn.GuideSlug, s.mediaBase, lm)
		up, err := s.backend.Upsert(ctx, UpsertRequest{
			Channel: ch,
			Key:     key,
			Body:    postBody,
			Pin:     false,
		})
		if err != nil {
			s.log.Warn("help forum reported entry publish failed", "channel", ch, "key", key, "err", err)
			continue
		}
		if up.Created {
			res.Created++
		} else {
			res.Updated++
		}
		res.PostIDs[lm.Code] = up.ID
		dyn.Titles[lm.Code] = loc.Title
		dyn.Bodies[lm.Code] = loc.Body
		dyn.PostIDs[lm.Code] = up.ID
	}

	if res.Created == 0 && res.Updated == 0 {
		return res, fmt.Errorf("failed to publish %s to any help channel", key)
	}
	s.published.Add(1)

	s.mu.Lock()
	if s.remoteByKey[key] == nil {
		s.remoteByKey[key] = map[string]RemoteEntry{}
	}
	for code, id := range dyn.PostIDs {
		lm := LookupLang(code)
		s.remoteByKey[key][lm.HelpChannel] = RemoteEntry{
			ID:       id,
			Channel:  lm.HelpChannel,
			Key:      key,
			Body:     dyn.Bodies[code],
			Official: true,
		}
	}
	s.dynamicByKey[key] = dyn
	s.mu.Unlock()

	pref := LookupLang(preferredLang)
	pid := res.PostIDs[pref.Code]
	ch := pref.HelpChannel
	if pid == 0 && res.PostIDs["en"] > 0 {
		pid = res.PostIDs["en"]
		ch = "help"
	}
	res.ChannelLink = AppForumLink(ch, pid)
	return res, nil
}

// Stats returns a snapshot of current sync and fast-path counters.
func (s *Service) Stats() Stats {
	if s == nil {
		return Stats{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	posts := 0
	for _, byCh := range s.remoteByKey {
		posts += len(byCh)
	}
	return Stats{
		CatalogCount:   len(s.catalog),
		DynamicCount:   len(s.dynamicByKey),
		SyncedChannels: append([]string(nil), s.activeChannels...),
		SyncedPosts:    posts,
		FastPathHits:   s.fastHits.Load(),
		PublishedCount: s.published.Load(),
		LastSync:       s.lastSync,
		AutoAdd:        s.autoAdd,
		BackendEnabled: s.backend != nil,
	}
}

func (s *Service) activeHelpChannels(ctx context.Context) []string {
	s.mu.RLock()
	cached := append([]string(nil), s.activeChannels...)
	s.mu.RUnlock()
	if len(cached) > 0 {
		return cached
	}
	list, err := s.backend.List(ctx, "", 50)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	s.activeChannels = append([]string(nil), list.Channels...)
	s.mu.Unlock()
	return list.Channels
}

func translateBatch(ctx context.Context, model investigate.Model, title, body string, langs []string) (map[string]struct{ Title, Body string }, error) {
	system := `Translate the following OpenPak player troubleshooting entry into each requested language.
Rules:
- Keep plain, friendly player language. Never introduce internal protocol/service names.
- Preserve exact error codes (e.g. 2123-0011), URLs, file paths, and OpenPak product names (OpenPak, Switch Patcher, Harbor, Quay, Marina, Hekate, Atmosphère).
- Respond with ONLY valid JSON mapping each language code to {"title":"...","body":"..."} (no markdown fences, no extra text).`
	user := fmt.Sprintf("Target languages: %s\n\nEnglish title:\n%s\n\nEnglish body:\n%s",
		strings.Join(langs, ", "), title, body)
	reply, err := model.Complete(ctx, []agy.Message{
		{Role: agy.RoleSystem, Content: system},
		{Role: agy.RoleUser, Content: user},
	}, nil)
	if err != nil {
		return nil, err
	}
	clean := strings.TrimSpace(reply.Content)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(strings.TrimSpace(clean), "```")
	clean = strings.TrimSpace(clean)
	if start, end := strings.IndexByte(clean, '{'), strings.LastIndexByte(clean, '}'); start >= 0 && end > start {
		clean = clean[start : end+1]
	}
	var parsed map[string]struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return nil, fmt.Errorf("parse batch translation: %w", err)
	}
	out := make(map[string]struct{ Title, Body string }, len(parsed))
	for k, v := range parsed {
		out[NormalizeLang(k)] = struct{ Title, Body string }{Title: v.Title, Body: v.Body}
	}
	return out, nil
}

func formatDynamicPost(tag, title, body, guideSlug, mediaBase string, l Language) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "**[%s] %s**\n\n%s", normalizeTag(tag), strings.TrimSpace(title), strings.TrimSpace(body))
	if guideSlug != "" {
		sb.WriteString("\n\n")
		videoURL := VideoURL(mediaBase, l.Code, guideSlug)
		appGuide := AppGuideLink(guideSlug)
		if l.VideoNoteForRU != "" {
			fmt.Fprintf(&sb, "🎬 **%s** %s: %s · %s", l.VideoLabel, l.VideoNoteForRU, appGuide, videoURL)
		} else {
			fmt.Fprintf(&sb, "🎬 **%s**: %s · %s", l.VideoLabel, appGuide, videoURL)
		}
	}
	return strings.TrimSpace(sb.String())
}

func parseForumPost(raw string) (tag, title, body string) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) == 0 {
		return "", "", ""
	}
	first := strings.TrimSpace(lines[0])
	first = strings.TrimPrefix(first, "**")
	first = strings.TrimSuffix(first, "**")
	first = strings.TrimSpace(first)
	if strings.HasPrefix(first, "[") {
		if idx := strings.Index(first, "]"); idx > 1 && idx < 24 {
			tag = strings.TrimSpace(first[1:idx])
			title = strings.TrimSpace(first[idx+1:])
		}
	}
	if title == "" {
		title = first
	}
	if len(lines) > 1 {
		body = strings.TrimSpace(strings.Join(lines[1:], "\n"))
	}
	return tag, title, body
}

func normalizeTag(raw string) string {
	if t, ok := allowedTags[strings.ToLower(strings.TrimSpace(raw))]; ok {
		return t
	}
	return "Other"
}

func sanitizeSlug(raw string) string {
	folded := foldText(raw)
	s := slugCleanRE.ReplaceAllString(folded, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	return s
}

func extractErrorCodes(text string) []string {
	matches := errorCodeRE.FindAllString(text, -1)
	return mergeUnique(nil, matches)
}

var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "that": true,
	"this": true, "your": true, "how": true, "fix": true, "error": true, "issue": true,
	"problem": true, "openpak": true, "when": true, "not": true, "can": true, "cannot": true,
}

func extractTopicKeywords(title string) []string {
	var out []string
	for _, w := range strings.Fields(foldText(title)) {
		w = strings.Trim(w, "()[]\"'.,:;!?/")
		if len(w) < 3 || stopWords[w] {
			continue
		}
		out = append(out, w)
	}
	return mergeUnique(nil, out)
}

func normalizeKeywords(list []string) []string {
	var out []string
	for _, kw := range list {
		kw = strings.TrimSpace(kw)
		if len(kw) >= 3 {
			out = append(out, kw)
		}
	}
	return mergeUnique(nil, out)
}

func mergeUnique(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, v := range list {
			k := strings.ToLower(strings.TrimSpace(v))
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

func containsTerm(haystack, term string) bool {
	if term == "" {
		return false
	}
	if strings.Contains(term, " ") || strings.ContainsAny(term, ".-_+") {
		return strings.Contains(haystack, term)
	}
	// Word boundary check for single tokens so "hoc" doesn't match "chocolate".
	idx := 0
	for {
		pos := strings.Index(haystack[idx:], term)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(term)
		leftOK := start == 0 || !isWordChar(haystack[start-1])
		rightOK := end == len(haystack) || !isWordChar(haystack[end])
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func foldText(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'à', 'á', 'â', 'ã', 'ä', 'å':
			sb.WriteByte('a')
		case 'ç':
			sb.WriteByte('c')
		case 'è', 'é', 'ê', 'ë':
			sb.WriteByte('e')
		case 'ì', 'í', 'î', 'ï':
			sb.WriteByte('i')
		case 'ñ':
			sb.WriteByte('n')
		case 'ò', 'ó', 'ô', 'õ', 'ö':
			sb.WriteByte('o')
		case 'ù', 'ú', 'û', 'ü':
			sb.WriteByte('u')
		case 'ý', 'ÿ':
			sb.WriteByte('y')
		case 'ł':
			sb.WriteByte('l')
		case 'ś':
			sb.WriteByte('s')
		case 'ć':
			sb.WriteByte('c')
		case 'ź', 'ż':
			sb.WriteByte('z')
		case 'ą':
			sb.WriteByte('a')
		case 'ę':
			sb.WriteByte('e')
		case 'ń':
			sb.WriteByte('n')
		default:
			sb.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(sb.String()), " ")
}
