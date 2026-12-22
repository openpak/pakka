// Package moderation monitors chat conversations across Discord, Pakka player
// chat, and external OpenPak chat services using a two-tier multilingual model
// pipeline: a lightweight monitor model screens incoming messages, edits, and
// attachment filenames in conversation context, and an optional stronger
// decision model confirms flagged items and recommends an action. An optional
// warning policy applies timeouts, auto-deletes confirmed piracy, support
// channel bot-spam, and high-severity posts, and enforces tiered piracy and
// bot-spam escalation ladders.
package moderation

import (
	"context"
	"time"
)

// Severity grades a moderation finding.
type Severity string

const (
	SeverityNone   Severity = "none"
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// SuggestedAction is the model's advisory recommendation for a human moderator.
type SuggestedAction string

const (
	SuggestNone    SuggestedAction = "none"
	SuggestWarn    SuggestedAction = "warn"
	SuggestSilence SuggestedAction = "silence"
	SuggestKick    SuggestedAction = "kick"
	SuggestBan     SuggestedAction = "ban"
)

// CaseStatus tracks a moderation review case lifecycle.
type CaseStatus string

const (
	StatusWarned    CaseStatus = "warned"
	StatusReversed  CaseStatus = "reversed"
	StatusOpen      CaseStatus = "open"
	StatusDismissed CaseStatus = "dismissed"
	StatusSilenced  CaseStatus = "silenced"
	StatusKicked    CaseStatus = "kicked"
	StatusBanned    CaseStatus = "banned"
)

// Message is one chat message submitted to the conversation monitor.
type Message struct {
	pending *screening
	Gateway bool `json:"-"`
	// Source identifies where the chat lives: "discord", "player-chat",
	// "openpak-chat", "openverse", etc.
	Source string `json:"source"`
	// GuildID is set for Discord messages (required for Discord mod actions).
	GuildID string `json:"guild_id,omitempty"`
	// RoomID identifies the channel, DM, or conversation thread.
	RoomID string `json:"room_id"`
	// RoomName is an optional human-readable room/channel label.
	RoomName string `json:"room_name,omitempty"`
	// MessageID is the source-native message identifier (used for jump links).
	MessageID string `json:"message_id,omitempty"`
	// ReplyToMessageID identifies the replied-to message when known.
	ReplyToMessageID string `json:"reply_to_message_id,omitempty"`
	// AuthorID is the source-native user or account identifier.
	AuthorID string `json:"author_id"`
	// AuthorName is an optional display name for moderator context.
	AuthorName string `json:"author_name,omitempty"`
	// Content is the message text.
	Content string `json:"content"`
	// Attachments lists sanitized filenames attached to the message.
	Attachments []string `json:"attachments,omitempty"`
	// ReviewOnly excludes restricted Discord conversations from automated penalties.
	ReviewOnly bool `json:"-"`
	// AuthorStaff marks Discord staff authors exempt from automated penalties.
	AuthorStaff bool `json:"-"`
	// AuthorBot marks bot-authored messages fetched in surrounding context
	// (e.g. Pakka's own replies) so the reviewer sees bot flood patterns.
	AuthorBot bool `json:"-"`
	// BotChannelKind identifies a Pakka auto-response support channel
	// ("help" or "bug-reports") for bot-spam flood detection.
	BotChannelKind string `json:"-"`
	// TargetsBot marks messages that directly mention, reply to, or invoke Pakka.
	TargetsBot bool `json:"-"`
	// Timestamp is when the message was sent (defaults to now).
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// ContextWindow holds surrounding conversation messages for second-pass review.
// Before and After are ordered oldest to newest and exclude the target message.
type ContextWindow struct {
	Before    []Message
	After     []Message
	RepliedTo *Message
}

// ContextFetcher retrieves deeper surrounding conversation context around a
// flagged message (before, replied-to, and after) for second-pass review.
type ContextFetcher func(ctx context.Context, msg Message) (ContextWindow, error)

// Assessment is the structured verdict from either the monitor or decision model.
type Assessment struct {
	Flag            bool            `json:"flag"`
	Severity        Severity        `json:"severity"`
	Category        string          `json:"category"`
	Reason          string          `json:"reason"`
	SuggestedAction SuggestedAction `json:"suggested_action"`
	Language        string          `json:"language,omitempty"`
}

// Case is a flagged conversation event awaiting or resolved by human moderator review.
type Case struct {
	SentAt          time.Time       `json:"sent_at,omitempty"`
	Strike          bool            `json:"strike,omitempty"`
	Deleted         bool            `json:"deleted,omitempty"`
	FirstApprover   string          `json:"first_approver,omitempty"`
	PolicyNote      string          `json:"policy_note,omitempty"`
	ID              string          `json:"id"`
	Status          CaseStatus      `json:"status"`
	CreatedAt       time.Time       `json:"created_at"`
	Source          string          `json:"source"`
	GuildID         string          `json:"guild_id,omitempty"`
	RoomID          string          `json:"room_id"`
	RoomName        string          `json:"room_name,omitempty"`
	MessageID       string          `json:"message_id,omitempty"`
	AuthorID        string          `json:"author_id"`
	AuthorName      string          `json:"author_name,omitempty"`
	Excerpt         string          `json:"excerpt"`
	Language        string          `json:"language,omitempty"`
	Severity        Severity        `json:"severity"`
	Category        string          `json:"category"`
	Reason          string          `json:"reason"`
	SuggestedAction SuggestedAction `json:"suggested_action"`
	MonitorModel    string          `json:"monitor_model,omitempty"`
	DecisionModel   string          `json:"decision_model,omitempty"`
	Confirmed       bool            `json:"confirmed"`
	ResolvedBy      string          `json:"resolved_by,omitempty"`
	ResolvedAt      *time.Time      `json:"resolved_at,omitempty"`
	ResolutionNote  string          `json:"resolution_note,omitempty"`
	// ReviewChannelID and ReviewMessageID link the Discord review card so the
	// bot can update/disable buttons once a moderator resolves the case.
	ReviewChannelID string `json:"review_channel_id,omitempty"`
	ReviewMessageID string `json:"review_message_id,omitempty"`
}
