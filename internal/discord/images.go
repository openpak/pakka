// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"pakka/internal/agy"
)

const imageDownloadTimeout = 10 * time.Second

// ImageFetcher downloads and validates Discord image attachments so Pakka's
// model backend can visually inspect screenshots sent in channels she replies to.
type ImageFetcher interface {
	DownloadImages(ctx context.Context, atts []AttachmentInfo) []agy.Image
}

// DiscordImageFetcher fetches image attachments exclusively from Discord's CDN
// hosts with strict size, count, redirect, and magic-byte validation.
type DiscordImageFetcher struct {
	client     *http.Client
	urlAllowed func(string) bool
	log        *slog.Logger
}

// NewDiscordImageFetcher creates an ImageFetcher pinned to Discord CDN hosts.
func NewDiscordImageFetcher(log *slog.Logger) *DiscordImageFetcher {
	if log == nil {
		log = slog.Default()
	}
	f := &DiscordImageFetcher{
		urlAllowed: isAllowedDiscordAttachmentURL,
		log:        log,
	}
	f.client = &http.Client{
		Timeout: imageDownloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return errors.New("too many redirects")
			}
			if !f.isURLAllowed(req.URL.String()) {
				return errors.New("redirect to disallowed host")
			}
			return nil
		},
	}
	return f
}

func (f *DiscordImageFetcher) isURLAllowed(raw string) bool {
	if f != nil && f.urlAllowed != nil {
		return f.urlAllowed(raw)
	}
	return isAllowedDiscordAttachmentURL(raw)
}

// DownloadImages downloads up to agy.MaxImagesPerCall valid images from atts
// (capped at agy.MaxTotalImageBytes total). Failures on individual attachments
// are logged and skipped so text triage always proceeds.
func (f *DiscordImageFetcher) DownloadImages(ctx context.Context, atts []AttachmentInfo) []agy.Image {
	if f == nil || len(atts) == 0 {
		return nil
	}
	client := f.client
	if client == nil {
		client = &http.Client{Timeout: imageDownloadTimeout}
	}
	var out []agy.Image
	seen := map[string]bool{}
	totalBytes := 0
	remaining := int64(agy.MaxTotalImageBytes)
	ctx, cancel := context.WithTimeout(ctx, imageDownloadTimeout)
	defer cancel()
	for _, a := range atts {
		if len(out) >= agy.MaxImagesPerCall || len(seen) >= 2*agy.MaxImagesPerCall || remaining <= 0 || ctx.Err() != nil {
			break
		}
		rawURL := strings.TrimSpace(a.URL)
		if rawURL == "" || seen[rawURL] {
			continue
		}
		if !isViewableImageAttachment(a.Filename, a.ContentType) {
			continue
		}
		if !f.isURLAllowed(rawURL) {
			continue
		}
		if a.Size > agy.MaxImageBytes || int64(a.Size) > remaining {
			f.log.Warn("discord image skipped: declared size exceeds limit", "size", a.Size)
			continue
		}
		seen[rawURL] = true
		img, err := f.downloadOne(ctx, client, a, rawURL, &remaining)
		if err != nil {
			f.log.Warn("discord image download failed")
			continue
		}
		if totalBytes+len(img.Data) > agy.MaxTotalImageBytes {
			f.log.Warn("discord image skipped: total image byte cap reached", "bytes", len(img.Data))
			continue
		}
		totalBytes += len(img.Data)
		out = append(out, img)
	}
	return out
}

func (f *DiscordImageFetcher) downloadOne(ctx context.Context, client *http.Client, att AttachmentInfo, rawURL string, remaining *int64) (agy.Image, error) {
	dlCtx, cancel := context.WithTimeout(ctx, imageDownloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return agy.Image{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return agy.Image{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return agy.Image{}, fmt.Errorf("status %d", resp.StatusCode)
	}
	if resp.ContentLength > *remaining {
		return agy.Image{}, errors.New("image exceeds remaining budget")
	}
	limit := min(*remaining, int64(agy.MaxImageBytes+1))
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	*remaining -= int64(len(data))
	if int64(len(data)) == limit && resp.ContentLength < 0 {
		return agy.Image{}, errors.New("unverified image length")
	}
	if err != nil {
		return agy.Image{}, err
	}
	if len(data) > agy.MaxImageBytes {
		return agy.Image{}, fmt.Errorf("exceeds %d byte limit", agy.MaxImageBytes)
	}
	ct := strings.TrimSpace(att.ContentType)
	if ct == "" {
		ct = resp.Header.Get("Content-Type")
	}
	return agy.PrepareImage(att.Filename, ct, data)
}

// isAllowedDiscordAttachmentURL enforces HTTPS and exact Discord CDN hostnames
// with no credentials or custom ports.
func isAllowedDiscordAttachmentURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "cdn.discordapp.com", "media.discordapp.net":
		return u.Path != "" && u.Path != "/"
	default:
		return false
	}
}

// isViewableImageAttachment reports whether filename/contentType identifies a
// raster image format that Pakka can download and visually inspect.
func isViewableImageAttachment(filename, contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	if ct != "" {
		switch ct {
		case "image/png", "image/jpeg", "image/jpg", "image/webp", "image/gif", "image/heic", "image/heif":
			return true
		default:
			return false
		}
	}
	switch strings.ToLower(path.Ext(strings.TrimSpace(filename))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".heic", ".heif":
		return true
	}
	return false
}

// hasImageAttachment reports whether any attachment in atts is a viewable image.
func hasImageAttachment(atts []AttachmentInfo) bool {
	for _, a := range atts {
		if isViewableImageAttachment(a.Filename, a.ContentType) {
			return true
		}
	}
	return false
}

// filterViewableImageAttachments returns only attachments eligible for visual inspection.
func filterViewableImageAttachments(atts []AttachmentInfo) []AttachmentInfo {
	var out []AttachmentInfo
	for _, a := range atts {
		if isViewableImageAttachment(a.Filename, a.ContentType) {
			out = append(out, a)
		}
	}
	return out
}
