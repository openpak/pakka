package publisher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Scope is one permission an actor can hold.
type Scope string

// The scopes. Tool scopes let an actor run a tool; Draft lets it queue
// proposals; Approve lets it release or reject the queue.
const (
	ScopeOpenVersePost      Scope = "openverse:post"
	ScopeOpenVerseCommunity Scope = "openverse:community"
	ScopeChatPublish        Scope = "community:publish"
	ScopeNewsPublish        Scope = "news:publish"
	ScopeBossQueue          Scope = "boss:queue"
	ScopeSplatfestPublish   Scope = "splatfest:publish"
	ScopeEventsPublish      Scope = "events:publish"
	ScopeRewardsGrant       Scope = "rewards:grant"
	ScopeDraft              Scope = "queue:draft"
	ScopeApprove            Scope = "queue:approve"
)

// ActorKind separates who is asking.
type ActorKind string

// The kinds of actor.
const (
	KindSystem ActorKind = "system" // Pakka's own scheduled jobs and event intake
	KindModel  ActorKind = "model"  // anything the language model asked for
	KindStaff  ActorKind = "staff"  // a person (Discord staff role or the admin key)
)

// Actor is the caller of a tool.
type Actor struct {
	Name   string
	Kind   ActorKind
	Scopes map[Scope]bool
}

func scopes(s ...Scope) map[Scope]bool {
	m := make(map[Scope]bool, len(s))
	for _, v := range s {
		m[v] = true
	}
	return m
}

// System is Pakka's own jobs: they may post and queue, nothing else.
func System(job string) Actor {
	return Actor{Name: "system:" + job, Kind: KindSystem, Scopes: scopes(ScopeOpenVersePost, ScopeDraft)}
}

// Model is the language model: it can only propose.
func Model() Actor {
	return Actor{Name: "model", Kind: KindModel, Scopes: scopes(ScopeDraft)}
}

// Staff is a person with the staff role (or the admin key).
func Staff(name string) Actor {
	return Actor{Name: "staff:" + name, Kind: KindStaff, Scopes: scopes(
		ScopeOpenVersePost, ScopeOpenVerseCommunity, ScopeChatPublish, ScopeNewsPublish, ScopeBossQueue, ScopeSplatfestPublish, ScopeEventsPublish, ScopeRewardsGrant, ScopeDraft, ScopeApprove)}
}

// Tool names.
const (
	ToolChat            = "community.publish"
	ToolPost            = "openverse.post"
	ToolCommunity       = "openverse.community"
	ToolNews            = "news.publish"
	ToolBoss            = "boss.notify"
	ToolSplatfest       = "splatfest.publish"
	ToolSplatfestReward = "splatfest.reward"
	ToolEventPublish    = "events.publish"
	ToolEventReward     = "events.reward"
	ToolOfficialGift    = "official.gift_drop"
)

// Categories. The auto-eligible ones may auto-publish when templated; the rest
// always wait for a staff member.
const (
	CatNewsMirror = "news_mirror"
	CatSplatfest  = "splatfest"
	CatLiveEvent  = "live_event"
	CatTournament = "tournament"
	CatCourse     = "course"
	CatHighlights = "highlights"
	CatAnnounce   = "announcement"
	CatCommunity  = "community"
	CatNews       = "news"
	CatBoss       = "boss"
)

// autoCategories are the only categories that may publish without a
// reviewer, and only with a template. Fixed in code on purpose.
var autoCategories = map[string]bool{CatNewsMirror: true, CatSplatfest: true, CatLiveEvent: true, CatTournament: true, CatCourse: true}

// AllCategories lists every category.
func AllCategories() []string {
	return []string{CatNewsMirror, CatSplatfest, CatLiveEvent, CatTournament, CatCourse, CatHighlights, CatAnnounce, CatCommunity, CatNews, CatBoss}
}

// IsAutoCategory reports whether a category may publish unreviewed (when templated).
func IsAutoCategory(c string) bool { return autoCategories[c] }

// CommunityRef names an OpenVerse community; the first field that matches wins.
type CommunityRef struct {
	ID      string `json:"id,omitempty"`
	TitleID string `json:"title_id,omitempty"`
	Name    string `json:"name,omitempty"`
}

// SplatfestPlan defines a scheduled Splatfest proposal for Splatoon 1 (BOSS),
// Splatoon 2 (BCAT), or Splatoon 3 (NPLN).
type SplatfestPlan struct {
	Game             string       `json:"game"`
	ID               string       `json:"id"`
	Title            string       `json:"title,omitempty"`
	Teams            []string     `json:"teams"`
	Colors           [][4]float32 `json:"colors,omitempty"`
	SpecialStage     *int         `json:"special_stage,omitempty"`
	Stages           []int        `json:"stages,omitempty"`
	Regions          []string     `json:"regions,omitempty"`
	GameData         string       `json:"game_data,omitempty"`
	GameDataRevision string       `json:"game_data_revision,omitempty"`
	Announce         time.Time    `json:"announce"`
	Start            time.Time    `json:"start"`
	Mid              *time.Time   `json:"mid,omitempty"`
	End              time.Time    `json:"end"`
	Result           *time.Time   `json:"result,omitempty"`
	Close            *time.Time   `json:"close,omitempty"`
}

// SplatfestRewardPlan defines a staff-approved batch OpenPak Rewards grant
// for participants of a Splatoon 1/2/3 Splatfest.
type SplatfestRewardPlan struct {
	Game       string `json:"game"`
	FestID     string `json:"fest_id"`
	ItemID     string `json:"item_id"`
	Kind       string `json:"kind,omitempty"`
	Reason     string `json:"reason"`
	MinMatches int    `json:"min_matches,omitempty"`
	WinnerOnly bool   `json:"winner_only,omitempty"`
	Team       string `json:"team,omitempty"`
}

// Validate normalizes and checks a SplatfestRewardPlan.
func (p *SplatfestRewardPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: splatfest reward plan is required", ErrBadAction)
	}
	p.Game = strings.ToLower(strings.TrimSpace(p.Game))
	switch p.Game {
	case "s1", "s2", "s3":
	default:
		return fmt.Errorf("%w: unknown splatfest game %q (want s1, s2, or s3)", ErrBadAction, p.Game)
	}
	p.FestID = strings.TrimSpace(p.FestID)
	if p.FestID == "" || strings.Contains(p.FestID, "/") {
		return fmt.Errorf("%w: fest_id is invalid", ErrBadAction)
	}
	p.ItemID = strings.TrimSpace(p.ItemID)
	if p.ItemID == "" {
		return fmt.Errorf("%w: item_id is required", ErrBadAction)
	}
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if p.Kind == "" {
		p.Kind = "event"
	}
	if p.Kind != "event" && p.Kind != "supporter" {
		return fmt.Errorf("%w: kind must be event or supporter", ErrBadAction)
	}
	p.Reason = strings.TrimSpace(p.Reason)
	if p.Reason == "" {
		return fmt.Errorf("%w: reason is required", ErrBadAction)
	}
	if p.MinMatches < 0 {
		return fmt.Errorf("%w: min_matches must be >= 0", ErrBadAction)
	}
	if p.MinMatches == 0 {
		p.MinMatches = 1
	}
	p.Team = strings.TrimSpace(p.Team)
	if p.WinnerOnly && p.Team != "" {
		return fmt.Errorf("%w: winner_only and team filter are mutually exclusive", ErrBadAction)
	}
	return nil
}

// Validate normalizes and validates a SplatfestPlan for its target game.
func (p *SplatfestPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: splatfest plan is required", ErrBadAction)
	}
	p.Game = strings.ToLower(strings.TrimSpace(p.Game))
	p.ID = strings.TrimSpace(p.ID)
	p.Title = strings.TrimSpace(p.Title)
	p.GameData = strings.TrimSpace(p.GameData)
	p.GameDataRevision = strings.TrimSpace(p.GameDataRevision)

	hasCtrl := func(s string) bool {
		for _, r := range s {
			if unicode.IsControl(r) {
				return true
			}
		}
		return false
	}

	switch p.Game {
	case "s1":
		n, err := strconv.ParseInt(p.ID, 10, 32)
		if err != nil || n <= 0 {
			return fmt.Errorf("%w: s1 festival id must be a positive 32-bit integer", ErrBadAction)
		}
		p.ID = strconv.FormatInt(n, 10)
		if len(p.Teams) != 2 {
			return fmt.Errorf("%w: s1 requires exactly two teams", ErrBadAction)
		}
		seen := map[string]bool{}
		for i, raw := range p.Teams {
			t := strings.TrimSpace(raw)
			if t == "" || utf8.RuneCountInString(t) > 12 || len(t) > 12 || hasCtrl(t) {
				return fmt.Errorf("%w: s1 team %d must be 1..12 characters without control characters", ErrBadAction, i+1)
			}
			low := strings.ToLower(t)
			if seen[low] {
				return fmt.Errorf("%w: duplicate team %q", ErrBadAction, t)
			}
			seen[low] = true
			p.Teams[i] = t
		}
		if len(p.Stages) != 3 {
			return fmt.Errorf("%w: s1 requires exactly three distinct stages", ErrBadAction)
		}
		stageSeen := map[int]bool{}
		for _, st := range p.Stages {
			if st < 0 || st > 15 || stageSeen[st] {
				return fmt.Errorf("%w: s1 stages must be three distinct IDs between 0 and 15", ErrBadAction)
			}
			stageSeen[st] = true
		}
		if p.Result == nil || p.Result.IsZero() {
			return fmt.Errorf("%w: s1 result timestamp is required", ErrBadAction)
		}
		if p.Announce.IsZero() || !p.Announce.Before(p.Start) || !p.Start.Before(p.End) || !p.End.Before(*p.Result) {
			return fmt.Errorf("%w: s1 timestamps must satisfy announce < start < end < result", ErrBadAction)
		}
		return nil

	case "s3":
		if p.ID == "" || strings.Contains(p.ID, "/") || hasCtrl(p.ID) {
			return fmt.Errorf("%w: s3 festival id is invalid", ErrBadAction)
		}
		if len(p.Teams) < 2 || len(p.Teams) > 3 {
			return fmt.Errorf("%w: s3 requires 2 or 3 teams", ErrBadAction)
		}
		seen := map[string]bool{}
		for i, raw := range p.Teams {
			t := strings.TrimSpace(raw)
			if t == "" || strings.Contains(t, "/") || hasCtrl(t) {
				return fmt.Errorf("%w: invalid s3 team %q", ErrBadAction, raw)
			}
			low := strings.ToLower(t)
			if seen[low] {
				return fmt.Errorf("%w: duplicate team %q", ErrBadAction, t)
			}
			seen[low] = true
			p.Teams[i] = t
		}
		if p.GameData == "" || p.GameDataRevision == "" {
			return fmt.Errorf("%w: s3 game_data and game_data_revision are required", ErrBadAction)
		}
		var regs []string
		regSeen := map[string]bool{}
		for _, raw := range p.Regions {
			r := strings.ToLower(strings.TrimSpace(raw))
			if r == "" {
				continue
			}
			if strings.Contains(r, "/") {
				return fmt.Errorf("%w: invalid region %q", ErrBadAction, raw)
			}
			if !regSeen[r] {
				regSeen[r] = true
				regs = append(regs, r)
			}
		}
		p.Regions = regs
		if p.Mid == nil || p.Mid.IsZero() {
			return fmt.Errorf("%w: s3 mid timestamp is required", ErrBadAction)
		}
		closeAt := p.Close
		if closeAt == nil {
			closeAt = p.Result
		}
		if closeAt == nil || closeAt.IsZero() {
			return fmt.Errorf("%w: s3 close timestamp is required", ErrBadAction)
		}
		if p.Announce.IsZero() || !p.Announce.Before(p.Start) || !p.Start.Before(*p.Mid) || !p.Mid.Before(p.End) || !p.End.Before(*closeAt) {
			return fmt.Errorf("%w: s3 timestamps must satisfy announce < start < mid < end < close", ErrBadAction)
		}
		p.Close = closeAt
		return nil

	case "s2":
		n, err := strconv.ParseInt(p.ID, 10, 32)
		if err != nil || n <= 0 {
			return fmt.Errorf("%w: s2 festival id must be a positive 32-bit integer", ErrBadAction)
		}
		p.ID = strconv.FormatInt(n, 10)
		if len(p.Teams) != 2 {
			return fmt.Errorf("%w: s2 requires exactly two teams", ErrBadAction)
		}
		seen := map[string]bool{}
		for i, raw := range p.Teams {
			t := strings.TrimSpace(raw)
			if t == "" || utf8.RuneCountInString(t) > 12 || len(t) > 12 || hasCtrl(t) {
				return fmt.Errorf("%w: s2 team %d must be 1..12 characters without control characters", ErrBadAction, i+1)
			}
			low := strings.ToLower(t)
			if seen[low] {
				return fmt.Errorf("%w: duplicate team %q", ErrBadAction, t)
			}
			seen[low] = true
			p.Teams[i] = t
		}
		if len(p.Colors) != 0 && len(p.Colors) != 2 {
			return fmt.Errorf("%w: s2 colors must provide 0 or 2 RGBA tuples", ErrBadAction)
		}
		for i, col := range p.Colors {
			for _, ch := range col {
				if ch < 0 || ch > 1 {
					return fmt.Errorf("%w: s2 team %d color channels must be between 0 and 1", ErrBadAction, i+1)
				}
			}
		}
		if p.SpecialStage != nil && *p.SpecialStage < 0 {
			return fmt.Errorf("%w: s2 special_stage must be non-negative", ErrBadAction)
		}
		if p.Result == nil || p.Result.IsZero() {
			return fmt.Errorf("%w: s2 result timestamp is required", ErrBadAction)
		}
		if p.Announce.IsZero() || !p.Announce.Before(p.Start) || !p.Start.Before(p.End) || !p.End.Before(*p.Result) {
			return fmt.Errorf("%w: s2 timestamps must satisfy announce < start < end < result", ErrBadAction)
		}
		return nil

	default:
		return fmt.Errorf("%w: unknown splatfest game %q (want s1, s2, or s3)", ErrBadAction, p.Game)
	}
}

// Action is one thing Pakka may do. It is also what the queue stores.
type Action struct {
	Bulletin       string `json:"bulletin,omitempty"`
	BulletinTarget string `json:"bulletin_target,omitempty"`
	Revision       int    `json:"revision,omitempty"`
	Tool           string `json:"tool"`
	Category       string `json:"category"`
	// EventID makes the action idempotent end to end. Empty = assigned.
	EventID string `json:"event_id,omitempty"`

	// openverse.post
	Community CommunityRef `json:"community,omitempty"`
	Body      string       `json:"body,omitempty"`     // free text: always needs approval
	Template  string       `json:"template,omitempty"` // templated text: may auto-publish
	Facts     Facts        `json:"facts,omitempty"`
	ImageURL  string       `json:"image_url,omitempty"` // our own assets only
	Discuss   bool         `json:"discuss,omitempty"`   // add a "Discuss" link to the post
	// SendAsNews also publishes the post to the News channels that fit.
	SendAsNews bool `json:"send_as_news,omitempty"`

	// openverse.community, news.publish
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	TitleIDs    []string `json:"title_ids,omitempty"` // hex (news) or decimal (community)
	Channels    []string `json:"channels,omitempty"`  // explicit News topics

	// splatfest.publish & splatfest.reward
	Splatfest       *SplatfestPlan       `json:"splatfest,omitempty"`
	SplatfestReward *SplatfestRewardPlan `json:"splatfest_reward,omitempty"`

	// events.publish & events.reward
	LiveEvent       *EventPlan       `json:"live_event,omitempty"`
	LiveEventReward *EventRewardPlan `json:"live_event_reward,omitempty"`

	// official.gift_drop
	OfficialGift *OfficialGiftPlan `json:"official_gift,omitempty"`
}

// Known live-event kinds managed across owner services.
const (
	EventS3BigRun       = "s3_big_run"
	EventS3EggstraWork  = "s3_eggstra_work"
	EventS3Challenge    = "s3_challenge"
	EventMK8Cup         = "mk8_cup"
	EventMK8DCup        = "mk8d_cup"
	EventArmsPartyCrash = "arms_party_crash"
	EventSVTeraRaid     = "sv_tera_raid"
	EventT99MaximusCup  = "t99_maximus_cup"
)

// AllEventKinds returns all 8 live-event kinds in stable display order.
func AllEventKinds() []string {
	return []string{
		EventS3BigRun, EventS3EggstraWork, EventS3Challenge,
		EventMK8Cup, EventMK8DCup,
		EventArmsPartyCrash, EventSVTeraRaid, EventT99MaximusCup,
	}
}

// IsValidEventKind reports whether kind names a supported live-event type.
func IsValidEventKind(kind string) bool {
	switch kind {
	case EventS3BigRun, EventS3EggstraWork, EventS3Challenge,
		EventMK8Cup, EventMK8DCup, EventArmsPartyCrash,
		EventSVTeraRaid, EventT99MaximusCup:
		return true
	}
	return false
}

// EventKindCategory maps each event kind to its publisher category.
func EventKindCategory(kind string) string {
	switch kind {
	case EventMK8Cup, EventMK8DCup:
		return CatTournament
	default:
		return CatLiveEvent
	}
}

// EventPlan wraps an operator-submitted live-event definition for one backend kind.
type EventPlan struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id,omitempty"`
	Title   string          `json:"title,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// Validate normalizes and validates an EventPlan envelope.
func (p *EventPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: live event plan is required", ErrBadAction)
	}
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if !IsValidEventKind(p.Kind) {
		return fmt.Errorf("%w: unknown event kind %q", ErrBadAction, p.Kind)
	}
	trimmed := bytes.TrimSpace(p.Payload)
	if len(trimmed) < 2 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return fmt.Errorf("%w: payload must be a valid JSON object", ErrBadAction)
	}
	p.Payload = trimmed
	var meta map[string]any
	if err := json.Unmarshal(trimmed, &meta); err != nil {
		return fmt.Errorf("%w: invalid payload JSON: %v", ErrBadAction, err)
	}
	p.ID = strings.TrimSpace(p.ID)
	p.Title = strings.TrimSpace(p.Title)
	if p.ID == "" {
		for _, k := range []string{"id", "community_code"} {
			switch v := meta[k].(type) {
			case string:
				p.ID = strings.TrimSpace(v)
			case float64:
				p.ID = strconv.FormatInt(int64(v), 10)
			}
			if p.ID != "" {
				break
			}
		}
	}
	if p.Title == "" {
		for _, k := range []string{"title", "name", "event_type_id"} {
			if s, ok := meta[k].(string); ok && strings.TrimSpace(s) != "" {
				p.Title = strings.TrimSpace(s)
				break
			}
		}
	}
	return nil
}

// EventRewardPlan defines a staff-approved batch Rewards grant for a live event.
type EventRewardPlan struct {
	Kind       string `json:"kind"`
	EventID    string `json:"event_id"`
	Season     int    `json:"season,omitempty"`
	ItemID     string `json:"item_id"`
	RewardKind string `json:"reward_kind,omitempty"`
	Reason     string `json:"reason"`
	MinMatches int    `json:"min_matches,omitempty"`
	WinnerOnly bool   `json:"winner_only,omitempty"`
	Team       string `json:"team,omitempty"`
}

// Validate normalizes and checks an EventRewardPlan.
func (p *EventRewardPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: event reward plan is required", ErrBadAction)
	}
	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	if !IsValidEventKind(p.Kind) {
		return fmt.Errorf("%w: unknown event kind %q", ErrBadAction, p.Kind)
	}
	p.EventID = strings.TrimSpace(p.EventID)
	if p.EventID == "" || strings.Contains(p.EventID, "/") {
		return fmt.Errorf("%w: event_id is invalid", ErrBadAction)
	}
	if p.Season < 0 {
		return fmt.Errorf("%w: season must be >= 0", ErrBadAction)
	}
	p.ItemID = strings.TrimSpace(p.ItemID)
	if p.ItemID == "" {
		return fmt.Errorf("%w: item_id is required", ErrBadAction)
	}
	p.RewardKind = strings.ToLower(strings.TrimSpace(p.RewardKind))
	if p.RewardKind == "" {
		p.RewardKind = "event"
	}
	if p.RewardKind != "event" && p.RewardKind != "supporter" {
		return fmt.Errorf("%w: reward_kind must be event or supporter", ErrBadAction)
	}
	p.Reason = strings.TrimSpace(p.Reason)
	if p.Reason == "" {
		return fmt.Errorf("%w: reason is required", ErrBadAction)
	}
	if p.MinMatches < 0 {
		return fmt.Errorf("%w: min_matches must be >= 0", ErrBadAction)
	}
	if p.MinMatches == 0 {
		p.MinMatches = 1
	}
	p.Team = strings.TrimSpace(p.Team)
	if p.WinnerOnly && p.Team != "" {
		return fmt.Errorf("%w: winner_only and team filter are mutually exclusive", ErrBadAction)
	}
	return nil
}

// OfficialGiftPlan defines a staff-approved PakkaOfficial in-game gift drop
// (e.g. ACNH message_cards postcard with attached item or /api/v1/rewards drop).
type OfficialGiftPlan struct {
	Game          string     `json:"game"`
	EventID       string     `json:"event_id"`
	SeriesID      string     `json:"series_id,omitempty"`
	Title         string     `json:"title,omitempty"`
	Channel       string     `json:"channel,omitempty"`
	SenderName    string     `json:"sender_name,omitempty"`
	IslandName    string     `json:"island_name,omitempty"`
	Lang          string     `json:"lang,omitempty"`
	Header        string     `json:"header,omitempty"`
	Body          string     `json:"body,omitempty"`
	Footer        string     `json:"footer,omitempty"`
	StationeryID  uint16     `json:"stationery_id,omitempty"`
	ItemID        uint16     `json:"item_id,omitempty"`
	RemakeID      *int16     `json:"remake_id,omitempty"`
	ItemFreeParam uint32     `json:"item_free_param,omitempty"`
	MessageLabel  string     `json:"message_label,omitempty"`
	Targets       []uint64   `json:"targets,omitempty"`
	TargetMode    string     `json:"target_mode,omitempty"`
	StartAt       *time.Time `json:"start_at,omitempty"`
	EndAt         *time.Time `json:"end_at,omitempty"`
	Announce      bool       `json:"announce,omitempty"`
}

// Validate normalizes and checks an OfficialGiftPlan.
func (p *OfficialGiftPlan) Validate() error {
	if p == nil {
		return fmt.Errorf("%w: official gift plan is required", ErrBadAction)
	}
	p.Game = strings.ToLower(strings.TrimSpace(p.Game))
	if p.Game == "" {
		p.Game = "acnh"
	}
	if p.Game != "acnh" {
		return fmt.Errorf("%w: unsupported official gift game %q (want acnh)", ErrBadAction, p.Game)
	}
	p.EventID = strings.TrimSpace(p.EventID)
	if p.EventID == "" || strings.Contains(p.EventID, "/") {
		return fmt.Errorf("%w: event_id is required and cannot contain '/'", ErrBadAction)
	}
	p.SeriesID = strings.TrimSpace(p.SeriesID)
	p.Title = strings.TrimSpace(p.Title)
	p.Channel = strings.ToLower(strings.TrimSpace(p.Channel))
	if p.Channel == "" {
		p.Channel = "rewards"
	}
	if p.Channel != "message_cards" && p.Channel != "rewards" {
		return fmt.Errorf("%w: channel must be message_cards or rewards", ErrBadAction)
	}
	p.SenderName = strings.TrimSpace(p.SenderName)
	p.IslandName = strings.TrimSpace(p.IslandName)
	p.Lang = strings.TrimSpace(p.Lang)
	p.Header = strings.TrimSpace(p.Header)
	p.Body = strings.TrimSpace(p.Body)
	p.Footer = strings.TrimSpace(p.Footer)
	p.MessageLabel = strings.TrimSpace(p.MessageLabel)
	if p.Channel == "message_cards" && p.Body == "" {
		return fmt.Errorf("%w: message_cards channel requires body text", ErrBadAction)
	}
	if p.Channel == "rewards" && (p.ItemID == 0 || p.ItemID == 0xfffe) {
		return fmt.Errorf("%w: rewards channel requires a non-empty item_id", ErrBadAction)
	}
	p.TargetMode = strings.ToLower(strings.TrimSpace(p.TargetMode))
	if p.TargetMode == "" {
		if len(p.Targets) > 0 {
			p.TargetMode = "explicit"
		} else {
			p.TargetMode = "all_active"
		}
	}
	if p.TargetMode != "explicit" && p.TargetMode != "all_active" {
		return fmt.Errorf("%w: target_mode must be explicit or all_active", ErrBadAction)
	}
	if p.TargetMode == "explicit" && len(p.Targets) == 0 {
		return fmt.Errorf("%w: explicit target_mode requires targets", ErrBadAction)
	}
	if p.StartAt != nil && p.EndAt != nil && !p.EndAt.After(*p.StartAt) {
		return fmt.Errorf("%w: end_at must be after start_at", ErrBadAction)
	}
	return nil
}

// Facts are the checked values a template fills in.
type Facts map[string]string

// Result is what a tool reports.
type Result struct {
	// Status is "published", "exists" (repeat, nothing new) or "blocked".
	Status string            `json:"status"`
	Detail string            `json:"detail,omitempty"`
	Refs   map[string]string `json:"refs,omitempty"`
}

// Outcome is the answer to a submission.
type Outcome struct {
	// Mode is "published" (ran now) or "queued" (waits for approval).
	Mode    string  `json:"mode"`
	DraftID string  `json:"draft_id,omitempty"`
	Result  *Result `json:"result,omitempty"`
}

// Errors callers can match.
var (
	ErrKilled           = errors.New("publishing is switched off (kill switch)")
	ErrForbidden        = errors.New("actor lacks the scope for this tool")
	ErrCategoryDisabled = errors.New("category is switched off")
	ErrNotConfigured    = errors.New("publishing is not configured")
	ErrBadAction        = errors.New("invalid action")
)

// Draft statuses.
const (
	StatusPending   = "pending"
	StatusUncertain = "uncertain"
	StatusApproving = "approving"
	StatusPublished = "published"
	StatusRejected  = "rejected"
	StatusFailed    = "failed"
)

// Draft is a queued action waiting for a staff decision.
type Draft struct {
	Revision  uint64     `json:"revision"`
	ID        string     `json:"id"`
	Action    Action     `json:"action"`
	Preview   string     `json:"preview"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	Status    string     `json:"status"`
	Reviewer  string     `json:"reviewer,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	Result    *Result    `json:"result,omitempty"`
	Error     string     `json:"error,omitempty"`
	// RejectReason is the staff member's reason for a rejection.
	RejectReason string `json:"reject_reason,omitempty"`
	// Original is the action as the model proposed it, kept when a reviewer
	// edited the text before approving; EditedBy names that reviewer.
	Original *Action `json:"original,omitempty"`
	EditedBy string  `json:"edited_by,omitempty"`
}

// Edit is a reviewer's change to a draft's free text. Empty fields are left
// alone. Templated drafts have no free text and cannot be edited.
type Edit struct {
	Revision    *uint64 `json:"revision,omitempty"`
	Body        string  `json:"body,omitempty"`
	Title       string  `json:"title,omitempty"`
	Description string  `json:"description,omitempty"`
}

// Empty reports whether the edit changes nothing.
func (e Edit) Empty() bool { return e.Body == "" && e.Title == "" && e.Description == "" }

func (d Draft) String() string {
	return fmt.Sprintf("#%s [%s/%s] %s", d.ID, d.Action.Tool, d.Action.Category, d.Preview)
}
