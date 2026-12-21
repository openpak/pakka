// Package tickets connects Pakka's Discord ticket bridge to website's
// internal ticket endpoints (/internal/tickets/*). Website Postgres remains
// the single source of truth for every web, app, and Discord ticket.
package tickets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MaxAttachment matches website's support.MaxAttachment (10 MB).
const MaxAttachment = 10 << 20

// ErrNotFound reports a 404 from website's ticket store.
var ErrNotFound = errors.New("tickets: not found")

// Ticket is the wire representation of a website help ticket.
type Ticket struct {
	ID                     int64     `json:"id"`
	AccountID              string    `json:"account_id"`
	DisplayName            string    `json:"display_name"`
	Subject                string    `json:"subject"`
	Category               string    `json:"category"`
	Status                 string    `json:"status"`
	Assignee               string    `json:"assignee"`
	DiscordUserID          string    `json:"discord_user_id,omitempty"`
	DiscordThreadID        string    `json:"discord_thread_id,omitempty"`
	DiscordHeaderMessageID string    `json:"discord_header_message_id,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
	Messages               int       `json:"messages"`
}

// Message is one entry in a ticket thread.
type Message struct {
	ID             int64     `json:"id"`
	TicketID       int64     `json:"ticket_id"`
	AuthorID       string    `json:"author_id"`
	Staff          bool      `json:"staff"`
	Internal       bool      `json:"internal"`
	Body           string    `json:"body"`
	AttachmentName string    `json:"attachment_name,omitempty"`
	AttachmentType string    `json:"attachment_type,omitempty"`
	AttachmentSize int64     `json:"attachment_size,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// Event is pushed from website to Pakka's POST /v1/tickets/events.
type Event struct {
	Type          string   `json:"type"`   // "opened", "player_reply", "staff_reply", "updated"
	Source        string   `json:"source"` // "web", "app", "admin", "discord"
	Ticket        Ticket   `json:"ticket"`
	Message       *Message `json:"message,omitempty"`
	Actor         string   `json:"actor,omitempty"`
	NotifyDiscord string   `json:"notify_discord_user_id,omitempty"`
}

// Upload is an optional file forwarded between Discord and website.
type Upload struct {
	Name        string
	ContentType string
	Data        []byte
}

// CreateResult is returned by Store.Create.
type CreateResult struct {
	Ticket        Ticket   `json:"ticket"`
	Message       *Message `json:"message,omitempty"`
	Linked        bool     `json:"linked"`
	NotifyDiscord string   `json:"notify_discord_user_id,omitempty"`
}

// ReplyResult is returned by Store.PlayerReply and Store.StaffReply.
type ReplyResult struct {
	Ticket        Ticket   `json:"ticket"`
	Message       *Message `json:"message,omitempty"`
	NotifyDiscord string   `json:"notify_discord_user_id,omitempty"`
}

// TicketResult is returned by Get/ByThread/Bind/Update.
type TicketResult struct {
	Ticket        Ticket     `json:"ticket"`
	Messages      []*Message `json:"messages,omitempty"`
	NotifyDiscord string     `json:"notify_discord_user_id,omitempty"`
}

// Store is the website ticket API used by the Discord bridge.
type Store interface {
	Create(ctx context.Context, discordUserID, discordUsername, subject, category, message string, up *Upload) (CreateResult, error)
	ListForDiscord(ctx context.Context, discordUserID, status string) ([]Ticket, error)
	List(ctx context.Context, status string) ([]Ticket, error)
	Get(ctx context.Context, id int64) (TicketResult, error)
	ByThread(ctx context.Context, threadID string) (TicketResult, error)
	BindDiscord(ctx context.Context, id int64, threadID, headerMessageID string) (TicketResult, error)
	PlayerReply(ctx context.Context, id int64, discordUserID, message string, up *Upload) (ReplyResult, error)
	StaffReply(ctx context.Context, id int64, actor, message string, internal, closeTicket bool, up *Upload) (ReplyResult, error)
	Update(ctx context.Context, id int64, actor string, status, assignee *string) (TicketResult, error)
	FetchAttachment(ctx context.Context, ticketID, messageID int64) (Upload, error)
}

// Client calls website's /internal/tickets/* endpoints.
type Client struct {
	Check   func(subject, body, answer string) string
	BaseURL string
	Key     string
	HTTP    *http.Client
}

// NewClient constructs a ticket client for website.
func NewClient(baseURL, key string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Key:     strings.TrimSpace(key),
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.exec(req, out)
}

func (c *Client) doMultipart(ctx context.Context, method, path string, fields map[string]string, up *Upload, out any) error {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return err
		}
	}
	if up != nil && len(up.Data) > 0 {
		name := strings.TrimSpace(up.Name)
		if name == "" {
			name = "attachment.bin"
		}
		fw, err := mw.CreateFormFile("attachment", name)
		if err != nil {
			return err
		}
		if _, err := fw.Write(up.Data); err != nil {
			return err
		}
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.exec(req, out)
}

func (c *Client) exec(req *http.Request, out any) error {
	if c.BaseURL == "" || c.Key == "" {
		return errors.New("tickets: website client not configured")
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	cli := c.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errBody)
		if errBody.Error != "" {
			return fmt.Errorf("tickets: %s (status %d)", errBody.Error, resp.StatusCode)
		}
		return fmt.Errorf("tickets: status %d", resp.StatusCode)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *Client) Create(ctx context.Context, discordUserID, discordUsername, subject, category, message string, up *Upload) (CreateResult, error) {
	var res CreateResult
	if up != nil && len(up.Data) > 0 {
		err := c.doMultipart(ctx, http.MethodPost, "/internal/tickets", map[string]string{
			"discord_user_id":  discordUserID,
			"discord_username": discordUsername,
			"subject":          subject,
			"category":         category,
			"message":          message,
		}, up, &res)
		return res, err
	}
	err := c.doJSON(ctx, http.MethodPost, "/internal/tickets", map[string]any{
		"discord_user_id":  discordUserID,
		"discord_username": discordUsername,
		"subject":          subject,
		"category":         category,
		"message":          message,
	}, &res)
	return res, err
}

func (c *Client) ListForDiscord(ctx context.Context, discordUserID, status string) ([]Ticket, error) {
	q := url.Values{"discord_user_id": {discordUserID}}
	if status != "" {
		q.Set("status", status)
	}
	var res struct {
		Tickets []Ticket `json:"tickets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/internal/tickets?"+q.Encode(), nil, &res); err != nil {
		return nil, err
	}
	return res.Tickets, nil
}

func (c *Client) List(ctx context.Context, status string) ([]Ticket, error) {
	path := "/internal/tickets"
	if status != "" {
		path += "?status=" + url.QueryEscape(status)
	}
	var res struct {
		Tickets []Ticket `json:"tickets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	return res.Tickets, nil
}

func (c *Client) Get(ctx context.Context, id int64) (TicketResult, error) {
	var res TicketResult
	err := c.doJSON(ctx, http.MethodGet, "/internal/tickets/"+strconv.FormatInt(id, 10), nil, &res)
	return res, err
}

func (c *Client) ByThread(ctx context.Context, threadID string) (TicketResult, error) {
	var res TicketResult
	err := c.doJSON(ctx, http.MethodGet, "/internal/tickets/by-thread/"+url.PathEscape(threadID), nil, &res)
	return res, err
}

func (c *Client) BindDiscord(ctx context.Context, id int64, threadID, headerMessageID string) (TicketResult, error) {
	var res TicketResult
	err := c.doJSON(ctx, http.MethodPost, "/internal/tickets/"+strconv.FormatInt(id, 10)+"/discord", map[string]string{
		"discord_thread_id":         threadID,
		"discord_header_message_id": headerMessageID,
	}, &res)
	return res, err
}

func (c *Client) PlayerReply(ctx context.Context, id int64, discordUserID, message string, up *Upload) (ReplyResult, error) {
	var res ReplyResult
	path := "/internal/tickets/" + strconv.FormatInt(id, 10) + "/reply"
	if up != nil && len(up.Data) > 0 {
		err := c.doMultipart(ctx, http.MethodPost, path, map[string]string{
			"discord_user_id": discordUserID,
			"message":         message,
		}, up, &res)
		return res, err
	}
	err := c.doJSON(ctx, http.MethodPost, path, map[string]any{
		"discord_user_id": discordUserID,
		"message":         message,
	}, &res)
	return res, err
}

func (c *Client) StaffReply(ctx context.Context, id int64, actor, message string, internal, closeTicket bool, up *Upload) (ReplyResult, error) {
	var res ReplyResult
	path := "/internal/tickets/" + strconv.FormatInt(id, 10) + "/staff-reply"
	if up != nil && len(up.Data) > 0 {
		fields := map[string]string{
			"actor":   actor,
			"message": message,
		}
		if internal {
			fields["internal"] = "1"
		}
		if closeTicket {
			fields["close"] = "1"
		}
		err := c.doMultipart(ctx, http.MethodPost, path, fields, up, &res)
		return res, err
	}
	err := c.doJSON(ctx, http.MethodPost, path, map[string]any{
		"actor":    actor,
		"message":  message,
		"internal": internal,
		"close":    closeTicket,
	}, &res)
	return res, err
}

func (c *Client) Update(ctx context.Context, id int64, actor string, status, assignee *string) (TicketResult, error) {
	var res TicketResult
	err := c.doJSON(ctx, http.MethodPatch, "/internal/tickets/"+strconv.FormatInt(id, 10), map[string]any{
		"actor":    actor,
		"status":   status,
		"assignee": assignee,
	}, &res)
	return res, err
}

func (c *Client) FetchAttachment(ctx context.Context, ticketID, messageID int64) (Upload, error) {
	if c.BaseURL == "" || c.Key == "" {
		return Upload{}, errors.New("tickets: website client not configured")
	}
	path := fmt.Sprintf("/internal/tickets/%d/attachments/%d", ticketID, messageID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return Upload{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	cli := c.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return Upload{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Upload{}, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Upload{}, fmt.Errorf("tickets: attachment status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxAttachment+1))
	if err != nil {
		return Upload{}, err
	}
	if int64(len(data)) > MaxAttachment {
		return Upload{}, errors.New("tickets: attachment exceeds 10 MB")
	}
	return Upload{
		ContentType: resp.Header.Get("Content-Type"),
		Data:        data,
	}, nil
}
