package publisher

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	// newsTopic is the Switch-only general News channel every console
	// subscribes to.
	newsTopic = "openpak_news"
	maxTitle  = 100
	maxBody   = 1200
)

// channelsFor picks the News channels an action goes to: the explicit list
// when given, else the channel of each title id plus the general channel.
func channelsFor(a Action, chans []NewsChannel) ([]string, error) {
	live := map[string]NewsChannel{}
	for _, c := range chans {
		if !c.Retired {
			live[c.TopicID] = c
		}
	}
	set := map[string]bool{}
	if len(a.Channels) > 0 {
		for _, t := range a.Channels {
			if _, ok := live[t]; !ok {
				return nil, fmt.Errorf("%w: news channel %q does not exist", ErrBadAction, t)
			}
			set[t] = true
		}
	} else {
		if _, ok := live[newsTopic]; ok {
			set[newsTopic] = true
		}
		for _, tid := range a.TitleIDs {
			tid = strings.ToLower(strings.TrimSpace(tid))
			for _, c := range live {
				for _, app := range c.ApplicationIDs {
					if strings.ToLower(app) == tid {
						set[c.TopicID] = true
					}
				}
			}
		}
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("%w: no News channel fits", ErrBadAction)
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out, nil
}

// oneParagraph squeezes text into the single paragraph News bodies allow.
func oneParagraph(s string) string { return strings.Join(strings.Fields(s), " ") }

// fallbackMotif picks a channel-appropriate fallback motif; Switch News
// articles require an uploaded cover image (image_url) so this is never the
// primary cover, only metadata required by newsadmin.
func fallbackMotif(topics []string) string {
	for _, t := range topics {
		switch t {
		case "openpak_games":
			return "pad"
		case "openpak_help":
			return "question"
		case "openpak_workshop":
			return "gear"
		case "openpak_news":
			return "mark"
		}
	}
	return "burst"
}

func (s *Service) execNews(ctx context.Context, a Action) (Result, error) {
	if s.news == nil {
		return Result{}, ErrNotConfigured
	}
	if strings.TrimSpace(a.ImageURL) == "" {
		return Result{}, fmt.Errorf("%w: a Switch News article needs an image_url (game screenshot or custom cover image)", ErrBadAction)
	}
	key := "news:" + a.EventID
	if r, ok := s.done.get(key); ok {
		r.Status = "exists"
		return r, nil
	}
	// One publish at a time: it signs every container and takes a while.
	s.newsMu.Lock()
	defer s.newsMu.Unlock()
	if saved, ok := s.done.get(key); ok {
		saved.Status = "exists"
		return saved, nil
	}
	raw, _ := json.Marshal(a)
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(raw))
	checkpoint := "news-progress:" + a.EventID
	progress, ok := s.done.get(checkpoint)
	if ok && progress.Detail != fingerprint {
		return Result{}, fmt.Errorf("%w: a partially delivered article cannot be changed", ErrBadAction)
	}
	steps := map[string]string{}
	for k, v := range progress.Refs {
		steps[k] = v
	}
	save := func() error {
		snapshot := map[string]string{}
		for k, v := range steps {
			snapshot[k] = v
		}
		return s.done.put(checkpoint, Result{Detail: fingerprint, Refs: snapshot})
	}
	chans, err := s.news.Channels(ctx)
	if err != nil {
		return Result{}, err
	}
	topics, err := channelsFor(a, chans)
	if err != nil {
		return Result{}, err
	}
	art := NewsArticleCreate{
		Title:              truncBytes(strings.TrimSpace(a.Title), maxTitle),
		Body:               truncBytes(oneParagraph(a.Body), maxBody),
		Language:           "en-GB",
		SupportedLanguages: []string{"en-GB", "en-US"},
		LifetimeDays:       14,
		Priority:           100,
		Art:                map[string]any{"motif": fallbackMotif(topics)},
	}
	var apps []string
	for _, t := range a.TitleIDs {
		if len(t) == 16 {
			apps = append(apps, strings.ToLower(t))
		}
	}
	if len(apps) > 0 {
		art.More = map[string]any{"type": "game", "application_ids": apps}
	}
	b64, err := s.FetchImage(ctx, a.ImageURL)
	if err != nil {
		return Result{}, err
	}
	banner, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return Result{}, fmt.Errorf("%w: image: %v", ErrBadAction, err)
	}
	var ids []string
	for _, t := range topics {
		var id uint32
		if raw := steps["article:"+t]; raw != "" {
			n, e := strconv.ParseUint(raw, 10, 32)
			if e != nil {
				return Result{}, e
			}
			id = uint32(n)
		} else {
			id, err = s.news.PostArticle(ctx, t, art)
			if err != nil {
				return Result{}, fmt.Errorf("news article in %s failed (created before: %s): %w", t, orNone(ids), err)
			}
			steps["article:"+t] = strconv.FormatUint(uint64(id), 10)
			if err = save(); err != nil {
				return Result{}, err
			}
		}
		if steps["cover:"+t] != "ok" {
			if err = s.news.PutArticleImage(ctx, t, id, banner); err != nil {
				return Result{}, fmt.Errorf("news image in %s failed: %w", t, err)
			}
			steps["cover:"+t] = "ok"
			if err = save(); err != nil {
				return Result{}, err
			}
		}
		ids = append(ids, t+":"+strconv.FormatUint(uint64(id), 10))
		s.markMirrored(t, id)
	}
	build, err := s.news.Publish(ctx, truncBytes("pakka "+a.EventID, 200))
	if err != nil {
		return Result{}, fmt.Errorf("news articles created (%s) but the publish failed: %w", strings.Join(ids, ","), err)
	}
	res := Result{Status: "published", Refs: map[string]string{"articles": strings.Join(ids, ","), "build": strconv.Itoa(build)}}
	_ = s.done.put(key, res)
	return res, nil
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "nothing"
	}
	return strings.Join(s, ",")
}

// truncBytes cuts s to at most n bytes on a rune boundary.
func truncBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[:n]
	for len(cut) > 0 && !validUTF8(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}
