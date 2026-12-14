// Package splatfest monitors Splatoon 1, Splatoon 2, and Splatoon 3 Splatfests,
// validates and dispatches staff-approved schedules to each game's owner service,
// and emits idempotent lifecycle announcements to OpenVerse and Discord.
package splatfest

import (
	"time"

	"pakka/internal/publisher"
)

// TeamStatus is one team's normalized view inside a Splatfest.
type TeamStatus struct {
	Index        int     `json:"index"`
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Participants int     `json:"participants"`
	Matches      int     `json:"matches,omitempty"`
	Wins         int     `json:"wins,omitempty"`
	Score        uint64  `json:"score,omitempty"`
	WinPercent   float64 `json:"win_percent,omitempty"`
}

// FestStatus is the normalized representation of a Splatfest across S1, S2, and S3.
type FestStatus struct {
	Game              string       `json:"game"`
	ID                string       `json:"id"`
	Title             string       `json:"title"`
	Phase             string       `json:"phase"` // scheduled | announced | live | halftime | final | closed | recorded
	Announce          *time.Time   `json:"announce,omitempty"`
	Start             *time.Time   `json:"start,omitempty"`
	Mid               *time.Time   `json:"mid,omitempty"`
	End               *time.Time   `json:"end,omitempty"`
	Result            *time.Time   `json:"result,omitempty"`
	Close             *time.Time   `json:"close,omitempty"`
	Stages            []int        `json:"stages,omitempty"`
	Regions           []string     `json:"regions,omitempty"`
	GameData          string       `json:"game_data,omitempty"`
	GameDataRevision  string       `json:"game_data_revision,omitempty"`
	Teams             []TeamStatus `json:"teams,omitempty"`
	TotalMatches      int          `json:"total_matches,omitempty"`
	TotalParticipants int          `json:"total_participants,omitempty"`
	LeaderIndex       *int         `json:"leader_index,omitempty"`
	LeaderName        string       `json:"leader_name,omitempty"`
	HasDecryptionKeys bool         `json:"has_decryption_keys,omitempty"`
}

// SplatfestParticipant represents one participant record fetched from S1/S2/S3.
type SplatfestParticipant struct {
	Namespace string `json:"namespace"`
	Subject   string `json:"subject"`
	UID       string `json:"uid,omitempty"`
	Team      string `json:"team,omitempty"`
	Matches   int64  `json:"matches"`
	Wins      int64  `json:"wins,omitempty"`
	Voted     bool   `json:"voted,omitempty"`
}

// RewardGrantPreview summarizes who would receive an OpenPak Rewards item grant.
type RewardGrantPreview struct {
	OK                bool                          `json:"ok"`
	Game              string                        `json:"game"`
	FestID            string                        `json:"fest_id"`
	FestTitle         string                        `json:"fest_title,omitempty"`
	ItemID            string                        `json:"item_id"`
	Kind              string                        `json:"kind"`
	Reason            string                        `json:"reason"`
	MinMatches        int                           `json:"min_matches"`
	WinnerOnly        bool                          `json:"winner_only,omitempty"`
	Team              string                        `json:"team,omitempty"`
	WinningTeam       string                        `json:"winning_team,omitempty"`
	TotalParticipants int                           `json:"total_participants"`
	EligibleCount     int                           `json:"eligible_count"`
	UnlinkedCount     int                           `json:"unlinked_count"`
	CanGrant          bool                          `json:"can_grant"`
	Note              string                        `json:"note,omitempty"`
	Sample            []SplatfestParticipant        `json:"sample,omitempty"`
	Plan              publisher.SplatfestRewardPlan `json:"plan"`
}

// GameSnapshot reports one game's reachability, publish capability, and fests.
type GameSnapshot struct {
	Game                string       `json:"game"`
	Label               string       `json:"label"`
	Configured          bool         `json:"configured"`
	Reachable           bool         `json:"reachable"`
	CanPublish          bool         `json:"can_publish"`
	CanReadParticipants bool         `json:"can_read_participants"`
	PublishNote         string       `json:"publish_note,omitempty"`
	Error               string       `json:"error,omitempty"`
	Current             *FestStatus  `json:"current,omitempty"`
	Fests               []FestStatus `json:"fests"`
}

// Snapshot is the combined status across all configured Splatoon games.
type Snapshot struct {
	CheckedAt       time.Time               `json:"checked_at"`
	CanGrantRewards bool                    `json:"can_grant_rewards"`
	Games           map[string]GameSnapshot `json:"games"`
}

// DryRunResult reports backend validation / dry-run output without publishing.
type DryRunResult struct {
	OK      bool                    `json:"ok"`
	Game    string                  `json:"game"`
	ID      string                  `json:"id"`
	Message string                  `json:"message"`
	Bytes   int                     `json:"bytes,omitempty"`
	SHA256  string                  `json:"sha256,omitempty"`
	Plan    publisher.SplatfestPlan `json:"plan"`
}

// PollSummary reports one watcher poll pass.
type PollSummary struct {
	CheckedAt time.Time `json:"checked_at"`
	Baselined bool      `json:"baselined,omitempty"`
	Posted    int       `json:"posted"`
	Errors    []string  `json:"errors,omitempty"`
}
