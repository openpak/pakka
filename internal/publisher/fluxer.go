package publisher

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"pakka/internal/store"
)

// PublicAnnouncement is an already published Pakka post from a checked public
// source. This sink is deliberately absent from the model and draft tools.
type PublicAnnouncement struct {
	ID   uint64
	Text string
}

// Fluxer mirrors a single public feed to a single provisioned Updates channel.
// One writer per feed. No credentials or message content enter the cursor.
type Fluxer struct {
	service                  *Service
	client                   http.Client
	endpoint, channel, token string
	cursor                   store.Doc
}

func (s *Service) NewFluxer(getenv func(string) string, source string) (*Fluxer, error) {
	origin := strings.TrimRight(strings.TrimSpace(getenv("PAKKA_FLUXER_ORIGIN")), "/")
	channel := strings.TrimSpace(getenv("PAKKA_FLUXER_UPDATES_CHANNEL"))
	token := strings.TrimSpace(getenv("PAKKA_FLUXER_BOT_TOKEN"))
	if origin == "" && channel == "" && token == "" {
		return nil, nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host ||
		!validSnowflake(channel) || !validSnowflake(source) || token == "" || strings.ContainsAny(token, " \t\r\n") || s.cfg.Store == nil {
		return nil, errors.New("Fluxer requires an HTTPS origin, bot token, updates and source channel IDs and durable storage")
	}
	key := sha256.Sum256([]byte(origin + "/" + channel + "/" + source))
	return &Fluxer{
		service: s, channel: channel, token: token,
		endpoint: origin + "/api/v1/channels/" + channel,
		client:   http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		cursor:   s.cfg.Store.Doc(fmt.Sprintf("fluxer-updates-%x", key[:12])),
	}, nil
}

func validSnowflake(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}

// Sync silently baselines the first snapshot, then checkpoints each confirmed
// delivery. Stop at the first failure so later messages cannot overtake it.
func (f *Fluxer) Sync(ctx context.Context, posts []PublicAnnouncement) error {
	if f.service.Killed() || !f.service.cfg.Categories[CatAnnounce] {
		return nil
	}
	var last *uint64
	if err := f.cursor.Load(&last); err != nil {
		return err
	}
	sort.Slice(posts, func(i, j int) bool { return posts[i].ID < posts[j].ID })
	if last == nil {
		var newest uint64
		if len(posts) > 0 {
			newest = posts[len(posts)-1].ID
		}
		return f.cursor.Save(newest)
	}
	for _, p := range posts {
		if p.ID <= *last {
			continue
		}
		if f.service.Killed() {
			return ErrKilled
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		e := AuditEntry{Actor: "system", Category: CatAnnounce, Tool: "fluxer.updates", EventID: fmt.Sprintf("fluxer:%s:%d", f.channel, p.ID), Event: "attempt"}
		if err := f.service.audit.Record(e); err != nil {
			return err
		}
		if err := f.send(ctx, p); err != nil {
			e.Event = "failed"
			e.Detail = err.Error()
			_ = f.service.audit.Record(e)
			return err
		}
		e.Event = "published"
		auditErr := f.service.audit.Record(e)
		if err := f.cursor.Save(p.ID); err != nil {
			return err
		}
		if auditErr != nil {
			return auditErr
		}
		*last = p.ID
	}
	return nil
}

func (f *Fluxer) send(ctx context.Context, p PublicAnnouncement) error {
	if strings.TrimSpace(p.Text) == "" || utf8.RuneCountInString(p.Text) > 4000 || strings.Contains(p.Text, "<@") || strings.Contains(p.Text, "<#") {
		return errors.New("invalid Fluxer announcement")
	}
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", f.channel, p.ID)))
	body, err := json.Marshal(map[string]any{
		"content": p.Text, "nonce": fmt.Sprintf("%x", hash[:12]),
		"allowed_mentions": map[string]any{"parse": []string{}, "replied_user": false},
	})
	if err != nil {
		return err
	}
	if err := f.checkDestination(ctx); err != nil {
		return err
	}
	if f.service.Killed() {
		return ErrKilled
	}
	var receipt struct {
		ID      string `json:"id"`
		Channel string `json:"channel_id"`
	}
	if err := f.request(ctx, http.MethodPost, "/messages", bytes.NewReader(body), &receipt); err != nil {
		return err
	}
	if !validSnowflake(receipt.ID) || receipt.Channel != f.channel {
		return errors.New("invalid Fluxer receipt")
	}
	return nil
}

// Require a guild text or announcement channel with an explicit @everyone
// Send Messages denial. The operator controls the separate bot exception.
func (f *Fluxer) checkDestination(ctx context.Context) error {
	var ch struct {
		ID         string `json:"id"`
		Guild      string `json:"guild_id"`
		Type       *int   `json:"type"`
		Overwrites []struct {
			ID    string `json:"id"`
			Type  int    `json:"type"`
			Deny  uint64 `json:"deny,string"`
			Allow uint64 `json:"allow,string"`
		} `json:"permission_overwrites"`
	}
	if err := f.request(ctx, http.MethodGet, "", nil, &ch); err != nil {
		return err
	}
	const sendMessages = 1 << 11
	if ch.ID == f.channel && validSnowflake(ch.Guild) && ch.Type != nil && (*ch.Type == 0 || *ch.Type == 5) {
		for _, p := range ch.Overwrites {
			if p.Type == 0 && p.ID == ch.Guild && p.Deny&sendMessages != 0 && p.Allow&sendMessages == 0 {
				return nil
			}
		}
	}
	return errors.New("Fluxer updates requires a read-only channel")
}

func (f *Fluxer) request(ctx context.Context, method, path string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, f.endpoint+path, body)
	if err != nil {
		return errors.New("invalid Fluxer endpoint")
	}
	req.Header.Set("Authorization", "Bot "+f.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return errors.New("Fluxer delivery unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result) != nil {
		return fmt.Errorf("Fluxer did not confirm request (HTTP %d)", resp.StatusCode)
	}
	return nil
}
