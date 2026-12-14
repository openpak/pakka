package splatfest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// RewardIdentity identifies one network player account to OpenPak Rewards.
type RewardIdentity struct {
	Namespace string `json:"namespace"`
	Subject   string `json:"subject"`
}

// RewardGrantSummary summarizes a chunked batch grant against POST /internal/v1/admin/grants.
type RewardGrantSummary struct {
	TotalSent    int
	Granted      int
	AlreadyOwned int
	Errors       int
	Unknown      []string
}

// RewardsClient pushes staff-approved Splatfest item/badge grants to OpenPak Rewards.
type RewardsClient struct {
	baseURL  string
	adminKey string
	hc       *http.Client
}

// NewRewardsClient configures an OpenPak Rewards admin grant client.
func NewRewardsClient(baseURL, adminKey string) *RewardsClient {
	return &RewardsClient{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		adminKey: strings.TrimSpace(adminKey),
		hc:       newHTTPClient(),
	}
}

func (c *RewardsClient) Configured() bool {
	return c != nil && c.baseURL != "" && c.adminKey != ""
}

const grantBatchSize = 500

// GrantIdentities resolves and grants an event/supporter item to identities in chunks of 500.
func (c *RewardsClient) GrantIdentities(ctx context.Context, actor, kind, itemID, reason string, identities []RewardIdentity) (RewardGrantSummary, error) {
	if !c.Configured() {
		return RewardGrantSummary{}, errors.New("rewards admin API is not configured")
	}
	var out RewardGrantSummary
	if len(identities) == 0 {
		return out, nil
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "pakka"
	}
	for i := 0; i < len(identities); i += grantBatchSize {
		end := i + grantBatchSize
		if end > len(identities) {
			end = len(identities)
		}
		chunk := identities[i:end]
		payload := struct {
			Kind       string           `json:"kind"`
			ItemID     string           `json:"item_id"`
			Reason     string           `json:"reason"`
			Identities []RewardIdentity `json:"identities"`
		}{
			Kind:       kind,
			ItemID:     itemID,
			Reason:     reason,
			Identities: chunk,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return out, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/admin/grants", bytes.NewReader(body))
		if err != nil {
			return out, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Key", c.adminKey)
		req.Header.Set("X-Admin-Actor", actor)
		resp, err := c.hc.Do(req)
		if err != nil {
			return out, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if rerr != nil {
			return out, rerr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var errObj struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(raw, &errObj)
			if errObj.Error != "" {
				return out, fmt.Errorf("rewards grant HTTP %d: %s", resp.StatusCode, errObj.Error)
			}
			return out, fmt.Errorf("rewards grant HTTP %d", resp.StatusCode)
		}
		var res struct {
			Results []struct {
				Status string `json:"status"`
			} `json:"results"`
			Unknown []string `json:"unknown"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return out, fmt.Errorf("decode rewards grant response: %w", err)
		}
		out.TotalSent += len(chunk)
		for _, r := range res.Results {
			switch r.Status {
			case "granted":
				out.Granted++
			case "already_owned":
				out.AlreadyOwned++
			case "error":
				out.Errors++
			}
		}
		out.Unknown = append(out.Unknown, res.Unknown...)
	}
	return out, nil
}
