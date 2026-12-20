// SPDX-License-Identifier: AGPL-3.0-only

package helpforum

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RemoteEntry is one public Help forum root topic returned by openpak-chat.
type RemoteEntry struct {
	ID       int64     `json:"id"`
	Channel  string    `json:"channel"`
	Key      string    `json:"key,omitempty"`
	Body     string    `json:"body"`
	Pinned   bool      `json:"pinned"`
	Official bool      `json:"official"`
	Replies  int       `json:"replies"`
	Created  time.Time `json:"created"`
}

// ListResponse is returned by GET /internal/community/help-entries.
type ListResponse struct {
	Channels []string      `json:"channels"`
	Entries  []RemoteEntry `json:"entries"`
}

// UpsertRequest is sent to POST /internal/community/help-entries.
type UpsertRequest struct {
	Channel string `json:"channel"`
	Key     string `json:"key"`
	Body    string `json:"body"`
	Pin     bool   `json:"pin"`
}

// UpsertResponse is returned by POST /internal/community/help-entries.
type UpsertResponse struct {
	ID      int64  `json:"id"`
	Channel string `json:"channel"`
	Key     string `json:"key"`
	Created bool   `json:"created"`
}

// Backend reads and writes Community Help forum entries on openpak-chat.
type Backend interface {
	List(ctx context.Context, channel string, limit int) (ListResponse, error)
	Upsert(ctx context.Context, req UpsertRequest) (UpsertResponse, error)
}

// HTTPClient talks to openpak-chat's X-Publish-Key help-entries endpoints.
type HTTPClient struct {
	baseURL string
	key     string
	http    *http.Client
}

// NewHTTPClient builds a Chat Help forum client, returning nil if unconfigured.
func NewHTTPClient(baseURL, publishKey string) *HTTPClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	publishKey = strings.TrimSpace(publishKey)
	if baseURL == "" || publishKey == "" {
		return nil
	}
	return &HTTPClient{
		baseURL: baseURL,
		key:     publishKey,
		http: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// List fetches active public Help forum channels and root topics.
func (c *HTTPClient) List(ctx context.Context, channel string, limit int) (ListResponse, error) {
	if c == nil {
		return ListResponse{}, fmt.Errorf("help forum backend not configured")
	}
	u := c.baseURL + "/internal/community/help-entries"
	q := url.Values{}
	if strings.TrimSpace(channel) != "" {
		q.Set("channel", strings.TrimSpace(channel))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if encoded := q.Encode(); encoded != "" {
		u += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ListResponse{}, err
	}
	req.Header.Set("X-Publish-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return ListResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ListResponse{}, fmt.Errorf("chat help-entries list HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out ListResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return ListResponse{}, fmt.Errorf("decode help-entries list: %w", err)
	}
	return out, nil
}

// Upsert creates or updates one official Pakka Help forum entry in a channel.
func (c *HTTPClient) Upsert(ctx context.Context, in UpsertRequest) (UpsertResponse, error) {
	if c == nil {
		return UpsertResponse{}, fmt.Errorf("help forum backend not configured")
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return UpsertResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/community/help-entries", bytes.NewReader(payload))
	if err != nil {
		return UpsertResponse{}, err
	}
	req.Header.Set("X-Publish-Key", c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return UpsertResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return UpsertResponse{}, fmt.Errorf("chat help-entries upsert HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out UpsertResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil {
		return UpsertResponse{}, fmt.Errorf("decode help-entries upsert: %w", err)
	}
	return out, nil
}
