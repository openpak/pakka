package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var bulletinKey = regexp.MustCompile("^[a-z0-9][a-z0-9-]{2,63}$")

func (s *Service) publishChat(ctx context.Context, a Action) (Result, error) {
	if a.BulletinTarget != s.bulletinTarget() || !s.BulletinsEnabled() {
		return Result{}, ErrNotConfigured
	}
	if s.bulletins != nil {
		return s.bulletins.publish(ctx, a)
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
	full := a.Title + "\n" + a.Body
	s.notifyWebsiteMentions(ctx, map[string]any{
		"source":   "announcement",
		"channel":  "updates",
		"root":     a.Bulletin,
		"post":     fmt.Sprintf("announcement:%s:%d", a.Bulletin, a.Revision),
		"revision": a.Revision,
		"body":     full,
	})
	return Result{Status: "published", Refs: map[string]string{"event": a.EventID}}, nil
}

// notifyWebsiteMentions asks the website API to fan out @openpakid, @everyone,
// and @game/@platform/@channel mentions for official Pakka posts cleanly and
// idempotently. Failures are logged without failing the primary publish.
func (s *Service) notifyWebsiteMentions(ctx context.Context, payload map[string]any) {
	if s == nil || s.cfg.WebsiteURL == "" || s.cfg.WebsiteKey == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, strings.TrimRight(s.cfg.WebsiteURL, "/")+"/internal/community/mentions", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.WebsiteKey)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if s.log != nil {
			s.log.Warn("publisher: website mentions notify failed", "err", err)
		}
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && s.log != nil {
		s.log.Warn("publisher: website mentions notify non-200", "status", res.StatusCode)
	}
}
