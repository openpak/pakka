// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

// Stock forum lists read the starter's first attachment, not its embed.
// Each worker checks at most one cover per poll, independently of publishing.
// The actual starter is authoritative after a restart or lost PATCH response.
type forumCovers struct {
	next map[string]time.Time
}

func newForumCovers(enabled string) *forumCovers {
	if enabled != "1" {
		return nil
	}
	return &forumCovers{next: make(map[string]time.Time)}
}
func (c *forumCovers) due(thread, art string, now time.Time) bool {
	return snowID(thread) && gameCover.MatchString(art) && !now.Before(c.next[thread])
}

func fetchForumCover(ctx context.Context, client *http.Client, art string) ([]byte, string, error) {
	if !gameCover.MatchString(art) {
		return nil, "", errors.New("invalid cover path")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://openpak.org"+art, nil)
	if err != nil {
		return nil, "", err
	}
	isolated := &http.Client{Transport: client.Transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := isolated.Do(req)
	if err != nil {
		return nil, "", errors.New("cover unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, "", fmt.Errorf("cover status %d", res.StatusCode)
	}
	const limit = 2 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit {
		return nil, "", errors.New("invalid cover size")
	}
	config, kind, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || (kind != "jpeg" && kind != "png") || config.Width < 1 || config.Height < 1 || config.Width > 2048 || config.Height > 2048 {
		return nil, "", errors.New("invalid cover format")
	}
	if _, _, err = image.Decode(bytes.NewReader(b)); err != nil {
		return nil, "", errors.New("incomplete cover")
	}
	return b, kind, nil
}

type coverStarter struct {
	fluxMessage
	Attachments []struct{ Filename string }
	Embeds      []struct{ Footer struct{ Text string } }
}

func (c *forumCovers) attach(ctx context.Context, d *fluxDesk, killed func() bool, now time.Time, thread, art, prefix, footer string) error {
	if killed() || !c.due(thread, art, now) {
		return nil
	}
	c.next[thread] = now.Add(time.Hour)
	path := "/channels/" + thread
	var th fluxThread
	if err := d.call(ctx, "GET", path, nil, &th); err != nil {
		return err
	}
	if th.ID != thread || th.Type != 11 || th.Guild != d.guild || th.Parent != d.forum || th.Owner != d.botID {
		return errors.New("cover thread mismatch")
	}
	var starter coverStarter
	path += "/messages/" + thread
	if err := d.call(ctx, "GET", path, nil, &starter); err != nil {
		return err
	}
	if starter.ID != thread || starter.Author.ID != d.botID || !starter.Author.Bot || starter.Webhook != "" ||
		(prefix == "" && footer == "") || prefix != "" && !strings.HasPrefix(starter.Content, prefix) ||
		footer != "" && (len(starter.Embeds) == 0 || starter.Embeds[0].Footer.Text != footer) {
		return errors.New("cover starter mismatch")
	}
	// Do not replace attachments, including any added outside this worker.
	if len(starter.Attachments) > 0 {
		c.next[thread] = now.Add(6 * 24 * time.Hour)
		return nil
	}
	b, kind, err := fetchForumCover(ctx, d.http, art)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err = writer.WriteField("payload_json", `{"allowed_mentions":{"parse":[]}}`); err != nil {
		return err
	}
	filename := "openpak-cover." + kind
	file, err := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {fmt.Sprintf(`form-data; name="files[0]"; filename="%s"`, filename)}, "Content-Type": {"image/" + kind}})
	if err != nil {
		return err
	}
	if _, err = file.Write(b); err != nil {
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	if killed() {
		return nil
	}
	var result coverStarter
	if err = d.request(ctx, "PATCH", path, writer.FormDataContentType(), buf.Bytes(), &result); err != nil {
		return err
	}
	if result.ID != thread || len(result.Attachments) != 1 || result.Attachments[0].Filename != filename {
		return errors.New("cover not confirmed")
	}
	c.next[thread] = now.Add(6 * 24 * time.Hour)
	return nil
}
