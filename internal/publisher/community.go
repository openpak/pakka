package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"
)

var bulletinKey = regexp.MustCompile("^[a-z0-9][a-z0-9-]{2,63}$")

func (s *Service) publishChat(ctx context.Context, a Action) (Result, error) {
	if s.cfg.ChatURL == "" || s.cfg.ChatKey == "" {
		return Result{}, ErrNotConfigured
	}
	payload, err := json.Marshal(map[string]any{"key": a.Bulletin, "revision": a.Revision, "title": a.Title, "body": a.Body})
	if err != nil {
		return Result{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", s.cfg.ChatURL+"/internal/community/announcements", bytes.NewReader(payload))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("X-Publish-Key", s.cfg.ChatKey)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer res.Body.Close()
	var receipt struct {
		Key      string
		Revision int
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&receipt) != nil || receipt.Key != a.Bulletin || receipt.Revision != a.Revision {
		return Result{}, fmt.Errorf("Community did not confirm revision %d (HTTP %d)", a.Revision, res.StatusCode)
	}
	return Result{Status: "published", Refs: map[string]string{"event": a.EventID}}, nil
}
