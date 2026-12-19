// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

type forumGame struct {
	ID                          int64
	Kind, Name, Console, Status string
	Verse                       string `json:"verse_url"`
	Art                         string `json:"art_url"`
}
type gameReceipt struct {
	Withdrawn        bool
	Thread, Revision string
	Checked          time.Time
}
type fluxGames struct {
	covers    *forumCovers
	desk      *fluxDesk
	doc       store.Doc
	killed    func() bool
	catalogue string
	items     []forumGame
	refresh   time.Time
	cursor    int
}

var verseCommunity = regexp.MustCompile(`^https://verse\.openpak\.org/communities/[1-9][0-9]{0,19}$`)
var gameCover = regexp.MustCompile(`^/(titles/icon/[A-Fa-f0-9]{16}|static/art/titles/[a-zA-Z0-9_-]+\.jpg(\?v=[a-f0-9]{10})?)$`)

func (g *fluxGames) load(ctx context.Context, now time.Time) error {
	if now.Before(g.refresh) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", g.catalogue, nil)
	if err != nil {
		return err
	}
	res, err := g.desk.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var feed struct{ Items []forumGame }
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil || len(raw) >= 4<<20 || res.StatusCode != 200 || json.Unmarshal(raw, &feed) != nil || len(feed.Items) == 0 {
		return errors.New("games catalogue unavailable")
	}
	seen := map[int64]bool{}
	for _, v := range feed.Items {
		if v.ID <= 0 || seen[v.ID] || v.Kind != "title" {
			return errors.New("invalid game catalogue")
		}
		seen[v.ID] = true
	}
	g.items = feed.Items
	g.refresh = now.Add(10 * time.Minute)
	return nil
}

func (g *fluxGames) tick(ctx context.Context, now time.Time) error {
	if g.killed() {
		return nil
	}
	if err := g.load(ctx, now); err != nil {
		return err
	}
	posts := map[string]gameReceipt{}
	if err := g.doc.Load(&posts); err != nil || posts == nil {
		return errors.New("games state unavailable")
	}
	for range g.items {
		// Advance even when one entry fails so it cannot starve the catalogue.
		i := g.cursor % len(g.items)
		g.cursor = i + 1
		v := g.items[i]
		key := strconv.FormatInt(v.ID, 10)
		old := posts[key]
		phase := map[string]string{"live": "Live", "beta": "Beta"}[v.Status]
		withdrawn := v.Status == "alpha" || v.Status == "planned" || v.Status == "requestable"
		if withdrawn && old.Thread == "" {
			continue
		}
		if !withdrawn && (phase == "" || !verseCommunity.MatchString(v.Verse)) {
			continue
		}
		title, console := boardLabel(v.Name), boardLabel(v.Console)
		if title == "" || console == "" {
			continue
		}
		raw, _ := json.Marshal(v)
		rev := fmt.Sprintf("%x", sha256.Sum256(raw))
		if old.Revision == rev && (withdrawn || now.Sub(old.Checked) < 6*24*time.Hour) {
			continue
		}
		d := g.desk
		tags, err := d.publishingForum(ctx, "games", "Live", "Beta")
		if err != nil {
			return err
		}
		if g.killed() {
			return nil
		}
		name := title + " · " + console
		prefix := "OpenPak game · " + key + "\n"
		msg := map[string]any{"allowed_mentions": map[string]any{"parse": []string{}}, "embeds": []any{}}
		applied := []string{}
		if withdrawn {
			msg["content"] = name + " · No longer available"
		} else {
			applied = []string{tags[phase]}
			if snowID(tags[console]) {
				applied = append(applied, tags[console])
			}
			msg["content"] = prefix + name + " · " + phase + "\nMessage Pakka · `!game " + key + "` for reports · `!verse " + key + "` for OpenVerse.\nReplies here stay in OpenPak Community."
			if gameCover.MatchString(v.Art) {
				msg["embeds"] = []any{map[string]any{"title": name, "thumbnail": map[string]string{"url": "https://openpak.org" + v.Art}}}
			}
		}
		id, err := d.publishThread(ctx, old.Thread, name, msg, applied, "", prefix, old.Withdrawn && !withdrawn)
		if err != nil {
			return err
		}
		if withdrawn {
			if err := d.call(ctx, "PATCH", "/channels/"+id, map[string]any{"archived": true, "locked": true}, nil); err != nil {
				return err
			}
		}
		posts[key] = gameReceipt{withdrawn, id, rev, now}
		if err := g.doc.Save(posts); err != nil {
			return err
		}
		break
	}
	if g.covers != nil {
		for _, v := range g.items {
			key := strconv.FormatInt(v.ID, 10)
			post := posts[key]
			if post.Withdrawn || (v.Status != "live" && v.Status != "beta") || !verseCommunity.MatchString(v.Verse) {
				continue
			}
			if g.covers.due(post.Thread, v.Art, now) {
				if _, err := g.desk.publishingForum(ctx, "games", "Live", "Beta"); err != nil {
					return err
				}
				return g.covers.attach(ctx, g.desk, g.killed, now, post.Thread, v.Art, "OpenPak game · "+key+"\n", "")
			}
		}
	}
	return nil
}
func StartFluxerGames(ctx context.Context, st *store.Store, pub *publisher.Service, log *slog.Logger) {
	env := os.Getenv
	if env("PAKKA_FLUXER_GAMES") == "" {
		return
	}
	d := &fluxDesk{origin: env("PAKKA_FLUXER_ORIGIN"), token: env("PAKKA_FLUXER_BOT_TOKEN"), guild: env("PAKKA_FLUXER_GUILD"), botID: env("PAKKA_FLUXER_BOT_ID"), forum: env("PAKKA_FLUXER_GAMES"), http: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if st == nil || pub == nil || d.origin != "https://community.openpak.org" || d.token == "" || !snowID(d.guild) || !snowID(d.botID) || !snowID(d.forum) {
		log.Error("invalid Fluxer games configuration")
		return
	}
	games := fluxGames{covers: newForumCovers(env("PAKKA_FLUXER_COVERS")), desk: d, catalogue: "https://openpak.org/api/v1/requests?kind=title", killed: pub.Killed, doc: st.Doc("fluxer-games-" + d.guild + "-" + d.forum)}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			if err := games.tick(ctx, time.Now()); err != nil {
				log.Warn("Fluxer games refresh incomplete", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
