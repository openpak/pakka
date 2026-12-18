// Package officialevents orchestrates recurring PakkaOfficial weekend gift
// drops and hosted island visits across game backends (starting with Animal
// Crossing: New Horizons via nx-baas), gated by Pakka's publisher review queue,
// audit log, and kill switch.
package officialevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"pakka/internal/publisher"
)

// GiftDropOutcome is the backend-agnostic summary returned by a DryRun or
// Deliver call on a GiftDropAdapter.
type GiftDropOutcome struct {
	EventID               string `json:"event_id"`
	Game                  string `json:"game"`
	Channel               string `json:"channel"`
	DryRun                bool   `json:"dry_run"`
	SenderUID             uint64 `json:"sender_uid,omitempty"`
	ItemID                uint16 `json:"item_id,omitempty"`
	CandidateCount        int    `json:"candidate_count"`
	EligibleCount         int    `json:"eligible_count"`
	DeliveredCount        int    `json:"delivered_count"`
	TotalDeliveredCount   int    `json:"total_delivered_count"`
	AlreadyDeliveredCount int    `json:"already_delivered_count"`
	SkippedOptOutCount    int    `json:"skipped_opt_out_count"`
	FailedCount           int    `json:"failed_count,omitempty"`
	PayloadBytes          int    `json:"payload_bytes,omitempty"`
	Digest                string `json:"digest,omitempty"`
}

// GiftDropStatus is the persisted status snapshot reported by a game backend
// for a single EventID.
type GiftDropStatus struct {
	EventID         string `json:"event_id"`
	Channel         string `json:"channel"`
	SenderUID       uint64 `json:"sender_uid,omitempty"`
	SenderName      string `json:"sender_name,omitempty"`
	ItemID          uint16 `json:"item_id,omitempty"`
	RemakeID        int16  `json:"remake_id,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	DeliveredCount  int    `json:"delivered_count"`
	SkippedOptOut   int    `json:"skipped_opt_out"`
	SkippedExisting int    `json:"skipped_existing"`
}

// GiftDropAdapter is implemented by each game service capable of delivering
// PakkaOfficial in-game gifts (ACNH via nx-baas today; future titles like
// Mystery Gifts or mailbox drops implement the same interface).
type GiftDropAdapter interface {
	Game() string
	Configured() bool
	DryRun(ctx context.Context, plan publisher.OfficialGiftPlan) (GiftDropOutcome, error)
	Deliver(ctx context.Context, plan publisher.OfficialGiftPlan) (GiftDropOutcome, error)
	Status(ctx context.Context, eventID string) (GiftDropStatus, bool, error)
}

// HTTPError carries a non-2xx backend HTTP status so server handlers can map
// 4xx vs 5xx accurately.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("backend HTTP %d", e.Status)
	}
	return fmt.Sprintf("backend HTTP %d: %s", e.Status, e.Body)
}

// ACNHAdapter delivers ACNH 3.0.3 postcards (message_cards) and official
// rewards (/api/v1/rewards) through nx-baas's internal game API.
type ACNHAdapter struct {
	baseURL string
	key     string
	http    *http.Client
}

// NewACNHAdapter builds an ACNHAdapter pointing at nx-baas's internal game-API
// base URL (e.g. http://openpak-nx-baas:20070) and X-Internal-Key.
func NewACNHAdapter(baseURL, internalKey string) *ACNHAdapter {
	return &ACNHAdapter{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		key:     strings.TrimSpace(internalKey),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (a *ACNHAdapter) Game() string { return "acnh" }

func (a *ACNHAdapter) Configured() bool {
	return a != nil && a.baseURL != "" && a.key != ""
}

type nxBaasGiftDropPayload struct {
	EventID       string   `json:"event_id"`
	Channel       string   `json:"channel,omitempty"`
	DryRun        bool     `json:"dry_run,omitempty"`
	SenderName    string   `json:"sender_name,omitempty"`
	IslandName    string   `json:"island_name,omitempty"`
	Lang          string   `json:"lang,omitempty"`
	Header        string   `json:"header,omitempty"`
	Body          string   `json:"body,omitempty"`
	Footer        string   `json:"footer,omitempty"`
	StationeryID  uint16   `json:"stationery_id,omitempty"`
	ItemID        uint16   `json:"item_id,omitempty"`
	RemakeID      *int16   `json:"remake_id,omitempty"`
	ItemFreeParam uint32   `json:"item_free_param,omitempty"`
	MessageLabel  string   `json:"message_label,omitempty"`
	Targets       []uint64 `json:"targets,omitempty"`
	TargetMode    string   `json:"target_mode,omitempty"`
}

func (a *ACNHAdapter) DryRun(ctx context.Context, plan publisher.OfficialGiftPlan) (GiftDropOutcome, error) {
	return a.post(ctx, plan, true)
}

func (a *ACNHAdapter) Deliver(ctx context.Context, plan publisher.OfficialGiftPlan) (GiftDropOutcome, error) {
	return a.post(ctx, plan, false)
}

func (a *ACNHAdapter) post(ctx context.Context, plan publisher.OfficialGiftPlan, dryRun bool) (GiftDropOutcome, error) {
	if !a.Configured() {
		return GiftDropOutcome{}, errors.New("nx-baas internal API is not configured")
	}
	payload := nxBaasGiftDropPayload{
		EventID:       plan.EventID,
		Channel:       plan.Channel,
		DryRun:        dryRun,
		SenderName:    plan.SenderName,
		IslandName:    plan.IslandName,
		Lang:          plan.Lang,
		Header:        plan.Header,
		Body:          plan.Body,
		Footer:        plan.Footer,
		StationeryID:  plan.StationeryID,
		ItemID:        plan.ItemID,
		RemakeID:      plan.RemakeID,
		ItemFreeParam: plan.ItemFreeParam,
		MessageLabel:  plan.MessageLabel,
		Targets:       plan.Targets,
		TargetMode:    plan.TargetMode,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return GiftDropOutcome{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/internal/acbaa/gift-drops", bytes.NewReader(raw))
	if err != nil {
		return GiftDropOutcome{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", a.key)
	resp, err := a.http.Do(req)
	if err != nil {
		return GiftDropOutcome{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return GiftDropOutcome{}, &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	var out GiftDropOutcome
	if err := json.Unmarshal(body, &out); err != nil {
		return GiftDropOutcome{}, fmt.Errorf("decode nx-baas gift-drop response: %w", err)
	}
	out.Game = a.Game()
	return out, nil
}

func (a *ACNHAdapter) Status(ctx context.Context, eventID string) (GiftDropStatus, bool, error) {
	if !a.Configured() {
		return GiftDropStatus{}, false, errors.New("nx-baas internal API is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/internal/acbaa/gift-drops/"+url.PathEscape(eventID), nil)
	if err != nil {
		return GiftDropStatus{}, false, err
	}
	req.Header.Set("X-Internal-Key", a.key)
	resp, err := a.http.Do(req)
	if err != nil {
		return GiftDropStatus{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return GiftDropStatus{}, false, nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return GiftDropStatus{}, false, &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	var st GiftDropStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return GiftDropStatus{}, false, err
	}
	return st, true, nil
}
