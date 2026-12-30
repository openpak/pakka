package liveevents

import (
	"time"

	"pakka/internal/publisher"
)

// Canonical live-event kind identifiers routed by Pakka.
const (
	KindS3BigRun       = publisher.EventS3BigRun
	KindS3EggstraWork  = publisher.EventS3EggstraWork
	KindS3Challenge    = publisher.EventS3Challenge
	KindMK8Cup         = publisher.EventMK8Cup
	KindMK8DCup        = publisher.EventMK8DCup
	KindArmsPartyCrash = publisher.EventArmsPartyCrash
	KindSVTeraRaid     = publisher.EventSVTeraRaid
	KindT99MaximusCup  = publisher.EventT99MaximusCup
)

// AllKinds returns all supported live-event kinds in display order.
func AllKinds() []string { return publisher.AllEventKinds() }

// IsValidKind reports whether kind is a supported live-event identifier.
func IsValidKind(kind string) bool { return publisher.IsValidEventKind(kind) }

// KindMeta describes fixed UI, publishing, and capability metadata for an event kind.
type KindMeta struct {
	Label             string
	GameName          string
	Category          string
	CommunityFallback string
	RewardsSupported  bool
}

var kindMetaTable = map[string]KindMeta{
	KindS3BigRun: {
		Label:             "Splatoon 3 Big Run",
		GameName:          "Splatoon 3",
		Category:          publisher.CatLiveEvent,
		CommunityFallback: "Splatoon 3",
		RewardsSupported:  true,
	},
	KindS3EggstraWork: {
		Label:             "Splatoon 3 Eggstra Work",
		GameName:          "Splatoon 3",
		Category:          publisher.CatLiveEvent,
		CommunityFallback: "Splatoon 3",
		RewardsSupported:  true,
	},
	KindS3Challenge: {
		Label:             "Splatoon 3 Challenge",
		GameName:          "Splatoon 3",
		Category:          publisher.CatLiveEvent,
		CommunityFallback: "Splatoon 3",
		RewardsSupported:  true,
	},
	KindMK8Cup: {
		Label:             "Mario Kart 8 Weekend Cup",
		GameName:          "Mario Kart 8",
		Category:          publisher.CatTournament,
		CommunityFallback: "Mario Kart 8",
		RewardsSupported:  true,
	},
	KindMK8DCup: {
		Label:             "Mario Kart 8 Deluxe Weekend Cup",
		GameName:          "Mario Kart 8 Deluxe",
		Category:          publisher.CatTournament,
		CommunityFallback: "Mario Kart 8 Deluxe",
		RewardsSupported:  true,
	},
	KindArmsPartyCrash: {
		Label:             "ARMS Party Crash",
		GameName:          "ARMS",
		Category:          publisher.CatLiveEvent,
		CommunityFallback: "ARMS",
		RewardsSupported:  true,
	},
	KindSVTeraRaid: {
		Label:             "Pokémon SV Tera Raid",
		GameName:          "Pokémon Scarlet & Violet",
		Category:          publisher.CatLiveEvent,
		CommunityFallback: "Pokémon Scarlet & Violet",
		RewardsSupported:  false,
	},
	KindT99MaximusCup: {
		Label:             "Tetris 99 Maximus Cup",
		GameName:          "Tetris 99",
		Category:          publisher.CatTournament,
		CommunityFallback: "Tetris 99",
		RewardsSupported:  true,
	},
}

// MetaFor returns the metadata entry for kind and whether kind is valid.
func MetaFor(kind string) (KindMeta, bool) {
	m, ok := kindMetaTable[kind]
	return m, ok
}

type ChallengeSlot struct{ Start, End time.Time }

// EventSummary normalizes status for one active, upcoming, or concluded event.
type EventSummary struct {
	ChallengeRule   *int              `json:"-"`
	ChallengeStages []int             `json:"-"`
	Slots           []ChallengeSlot   `json:"-"`
	Kind            string            `json:"kind"`
	ID              string            `json:"id"`
	Title           string            `json:"title,omitempty"`
	Phase           string            `json:"phase"`
	Start           *time.Time        `json:"start,omitempty"`
	End             *time.Time        `json:"end,omitempty"`
	Participants    int64             `json:"participants,omitempty"`
	TopScore        int64             `json:"top_score,omitempty"`
	Leader          string            `json:"leader,omitempty"`
	Extra           map[string]string `json:"extra,omitempty"`
}

// KindStatus summarizes backend configuration, reachability, and events for one kind.
type KindStatus struct {
	Kind       string         `json:"kind"`
	Label      string         `json:"label"`
	Category   string         `json:"category"`
	Configured bool           `json:"configured"`
	Reachable  bool           `json:"reachable"`
	CanPublish bool           `json:"can_publish"`
	CanRewards bool           `json:"can_rewards"`
	Error      string         `json:"error,omitempty"`
	Current    *EventSummary  `json:"current,omitempty"`
	Upcoming   []EventSummary `json:"upcoming,omitempty"`
	Events     []EventSummary `json:"events,omitempty"`
}

// Snapshot summarizes live-event state across all configured kinds.
type Snapshot struct {
	CheckedAt       time.Time             `json:"checked_at"`
	CanGrantRewards bool                  `json:"can_grant_rewards"`
	Kinds           map[string]KindStatus `json:"kinds"`
}

// DryRunResult reports non-mutating validation output from a game backend.
type DryRunResult struct {
	OK      bool           `json:"ok"`
	Kind    string         `json:"kind"`
	ID      string         `json:"id"`
	Title   string         `json:"title,omitempty"`
	Summary string         `json:"summary"`
	Detail  map[string]any `json:"detail,omitempty"`
}

// PollSummary reports one watcher poll pass.
type PollSummary struct {
	CheckedAt time.Time `json:"checked_at"`
	Baselined bool      `json:"baselined,omitempty"`
	Posted    int       `json:"posted"`
	Errors    []string  `json:"errors,omitempty"`
}

// RewardParticipant is one normalized player record eligible for reward filtering.
type RewardParticipant struct {
	Namespace string `json:"namespace"`
	Subject   string `json:"subject"`
	Team      string `json:"team,omitempty"`
	Matches   int    `json:"matches"`
	Score     int64  `json:"score,omitempty"`
}

// RewardGrantPreview summarizes who would receive an OpenPak Rewards item grant.
type RewardGrantPreview struct {
	OK                bool                      `json:"ok"`
	Kind              string                    `json:"kind"`
	EventID           string                    `json:"event_id"`
	EventTitle        string                    `json:"event_title,omitempty"`
	Season            int                       `json:"season,omitempty"`
	ItemID            string                    `json:"item_id"`
	RewardKind        string                    `json:"reward_kind"`
	Reason            string                    `json:"reason"`
	MinMatches        int                       `json:"min_matches"`
	WinnerOnly        bool                      `json:"winner_only,omitempty"`
	Team              string                    `json:"team,omitempty"`
	WinningTeam       string                    `json:"winning_team,omitempty"`
	TotalParticipants int                       `json:"total_participants"`
	EligibleCount     int                       `json:"eligible_count"`
	UnlinkedCount     int                       `json:"unlinked_count"`
	CanGrant          bool                      `json:"can_grant"`
	Note              string                    `json:"note,omitempty"`
	Sample            []RewardParticipant       `json:"sample,omitempty"`
	Plan              publisher.EventRewardPlan `json:"plan"`
}
