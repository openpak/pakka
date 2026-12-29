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
	"sort"
	"strconv"
	"strings"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/store"
)

type FluxEvent struct {
	ID, Game, Title, Detail, Code string
	Start, End                    time.Time
}
type FluxCalendarFeed struct {
	Incomplete bool `json:"-"`
	Checked    time.Time
	Events     []FluxEvent
	Cancelled  []string
}
type calendarPost struct {
	Refreshed                               time.Time
	Thread, Phase, Revision, Category, Name string
	Start, End                              time.Time
}
type fluxCalendar struct {
	direct      func(context.Context) FluxCalendarFeed
	covers      *forumCovers
	eventGroups bool
	reminders   bool
	desk        *fluxDesk
	doc         store.Doc
	cfg         publisher.Config
	killed      func() bool
}

var calendarArt = map[string]string{
	"Splatoon":                     "/static/art/titles/wii-u-splatoon.jpg",
	"Splatoon 2":                   "/titles/icon/01003BC0000A0000",
	"Splatoon 3":                   "/titles/icon/0100C2500FC20000",
	"ARMS":                         "/titles/icon/01009B500007C000",
	"Tetris 99":                    "/titles/icon/010040600C5CE000",
	"Pokémon Scarlet & Violet":     "/titles/icon/0100A3D008C5C000",
	"Mario Kart 8 · Wii U":         "/static/art/titles/wii-u-mario-kart-8.jpg",
	"Mario Kart 8 Deluxe · Switch": "/titles/icon/0100152000022000",
}
var cupCode = regexp.MustCompile("^[0-9]{12}$")

func (e FluxEvent) category() string {
	if calendarArt[e.Game] == "" || e.ID == "" || len(e.ID) > 100 || boardLabel(e.Title) == "" || e.Start.IsZero() || !e.End.After(e.Start) {
		return ""
	}
	switch {
	case strings.HasPrefix(e.Game, "Mario Kart 8") && strings.HasPrefix(e.ID, e.Game+"/"):
		return publisher.CatTournament
	case strings.HasPrefix(e.ID, "special/") && strings.HasPrefix(e.Title, "Splatfest"):
		return publisher.CatSplatfest
	case strings.HasPrefix(e.ID, "special/") || strings.HasPrefix(e.ID, "s3/") && e.Game == "Splatoon 3":
		return publisher.CatLiveEvent
	}
	return ""
}

func (e FluxEvent) marker() string {
	return fmt.Sprintf("Event %x", sha256.Sum256([]byte(e.ID)))[:18]
}

func (e FluxEvent) card(phase string) (string, map[string]any) {
	name := truncateRunes(e.Start.UTC().Format("02 Jan 15:04")+" UTC · "+e.Game+" · "+boardLabel(e.Title), 95)
	lines := []string{e.Game + " · " + boardLabel(e.Title), fmt.Sprintf("%s  ·  <t:%d:F> – <t:%d:F>", phase, e.Start.Unix(), e.End.Unix())}
	if phase == "Live" || phase == "Upcoming" {
		for _, line := range strings.Split(e.Detail, "\n") {
			if len(lines) >= 9 {
				break
			}
			if label := boardLabel(line); label != "" {
				lines = append(lines, label)
			}
		}
		if e.category() == publisher.CatTournament && cupCode.MatchString(e.Code) {
			lines = append(lines, "Official tournament code  ·  "+e.Code[:4]+"-"+e.Code[4:8]+"-"+e.Code[8:])
		}
		if phase == "Upcoming" {
			lines = append(lines, "\nFollow this post for the start notice. Find teammates in the replies.")
		}
	}
	msg := map[string]any{"content": strings.Join(lines, "\n"), "allowed_mentions": map[string]any{"parse": []string{}}}
	if path := calendarArt[e.Game]; path != "" {
		msg["embeds"] = []any{map[string]any{"title": e.Game, "footer": map[string]string{"text": e.marker()}, "thumbnail": map[string]string{"url": "https://openpak.org" + path}}}
	}
	return name, msg
}

func (c *fluxCalendar) fetch(ctx context.Context) (FluxCalendarFeed, error) {
	if c.direct != nil {
		return c.direct(ctx), ctx.Err()
	}
	var f FluxCalendarFeed
	req, err := http.NewRequestWithContext(ctx, "GET", c.cfg.ChatURL+"/internal/community/calendar", nil)
	if err != nil {
		return f, errors.New("invalid calendar origin")
	}
	req.Header.Set("X-Publish-Key", c.cfg.ChatKey)
	res, err := c.desk.http.Do(req)
	if err != nil {
		return f, errors.New("calendar transport unavailable")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil || len(data) >= 2<<20 || res.StatusCode != 200 || json.Unmarshal(data, &f) != nil || f.Events == nil {
		return f, errors.New("calendar unavailable")
	}
	return f, nil
}

func (c *fluxCalendar) forum(ctx context.Context) (map[string]string, error) {
	return c.desk.publishingForum(ctx, "calendar", "Live", "Upcoming", "Ended", "Cancelled")
}

func (d *fluxDesk) publishingForum(ctx context.Context, name string, required ...string) (map[string]string, error) {
	var ch fluxThread
	if err := d.call(ctx, "GET", "/channels/"+d.forum, nil, &ch); err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, tag := range ch.Tags {
		tags[tag.Name] = tag.ID
	}
	locked := false
	for _, p := range ch.Permissions {
		deny, ed := strconv.ParseUint(p.Deny, 10, 64)
		allow, ea := strconv.ParseUint(p.Allow, 10, 64)
		if ed != nil || ea != nil || allow&2048 != 0 && p.ID != d.botID {
			return nil, errors.New("forum publishing grant mismatch")
		}
		if p.ID == d.guild {
			locked = deny&2048 != 0
		}
	}
	if ch.Type != 15 || ch.Name != name || ch.ID != d.forum || ch.Guild != d.guild || !locked {
		return nil, errors.New("publishing forum mismatch")
	}
	for _, phase := range required {
		if !snowID(tags[phase]) {
			return nil, errors.New("forum tag missing")
		}
	}
	return tags, nil
}

func (c *fluxCalendar) tick(ctx context.Context, now time.Time) error {
	if c.killed() {
		return nil
	}
	f, err := c.fetch(ctx)
	if err != nil {
		return err
	}
	if f.Checked.After(now.Add(time.Minute)) || now.Sub(f.Checked) >= 2*time.Minute {
		return errors.New("stale calendar")
	}
	posts := map[string]calendarPost{}
	if err := c.doc.Load(&posts); err != nil || posts == nil {
		return errors.New("calendar state unavailable")
	}
	tags, err := c.forum(ctx)
	if err != nil {
		return err
	}
	events := map[string]FluxEvent{}
	cancelled := map[string]bool{}
	for _, id := range f.Cancelled {
		cancelled[id] = true
	}
	for _, e := range f.Events {
		if cat := e.category(); cat != "" && c.cfg.Categories[cat] {
			events[e.ID] = e
		}
	}
	// Omission can mean an offline feed. Only a confirmed cancellation or
	// the saved end time may close a discussion.
	dirty := false
	for id, p := range posts {
		if p.Phase == "Cancelled" || p.Phase == "Ended" {
			if now.After(p.End.Add(30 * 24 * time.Hour)) {
				delete(posts, id)
				dirty = true
			}
			delete(events, id)
			continue
		}
		if !c.cfg.Categories[p.Category] {
			continue
		}
		if _, ok := events[id]; !ok && (cancelled[id] || !p.End.After(now)) {
			events[id] = FluxEvent{ID: id, Start: p.Start, End: p.End}
		}
	}
	if dirty {
		if err := c.doc.Save(posts); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(events))
	for id := range events {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := events[ids[i]], events[ids[j]]
		if a.Start.Equal(b.Start) {
			return a.ID < b.ID
		}
		return a.Start.Before(b.Start)
	})
	var first error
	for _, id := range ids {
		if c.killed() {
			return nil
		}
		e := events[id]
		old, exists := posts[id]
		phase := "Upcoming"
		switch {
		case cancelled[id]:
			phase = "Cancelled"
		case !e.End.After(now):
			phase = "Ended"
		case !e.Start.After(now):
			phase = "Live"
		}
		if !exists && (phase == "Cancelled" || phase == "Ended" || e.Start.After(now.Add(28*24*time.Hour))) {
			continue
		}
		raw, _ := json.Marshal(e)
		rev := fmt.Sprintf("%s/%x", phase, sha256.Sum256(raw))
		if c.eventGroups && phase == "Live" {
			rev += "/groups"
		}
		if c.reminders && phase == "Upcoming" {
			rev += "/reminders"
		}
		if exists && old.Revision == rev && now.Sub(old.Refreshed) < 6*24*time.Hour {
			continue
		}
		next, err := c.apply(ctx, e, phase, tags[phase], old)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		next.Revision = rev
		next.Refreshed = now
		posts[id] = next
		// One change per poll, including backfill. Commit each confirmed receipt.
		return c.doc.Save(posts)
	}
	if first == nil && c.covers != nil {
		for _, id := range ids {
			e := events[id]
			post := posts[id]
			art := calendarArt[e.Game]
			if (post.Phase == "Live" || post.Phase == "Upcoming") && c.covers.due(post.Thread, art, now) {
				return c.covers.attach(ctx, c.desk, c.killed, now, post.Thread, art, "", e.marker())
			}
		}
	}
	return first
}

func (c *fluxCalendar) apply(ctx context.Context, e FluxEvent, phase, tag string, old calendarPost) (calendarPost, error) {
	d := c.desk
	name, msg := e.card(phase)
	findPlayers := ""
	if c.eventGroups && phase == "Live" {
		findPlayers = "Find players · DM Pakka `!lobby event " + strings.TrimPrefix(e.marker(), "Event ") + "`."
		msg["content"] = msg["content"].(string) + "\n" + findPlayers
	}
	if c.reminders && phase == "Upcoming" {
		msg["content"] = msg["content"].(string) + "\nFor a private reminder, DM Pakka `!remind " + strings.TrimPrefix(e.marker(), "Event ") + "`."
	}
	cat := e.category()
	closing := phase == "Cancelled" || phase == "Ended"
	if closing {
		name, cat = old.Name, old.Category
		msg["content"] = phase + " · " + name
		msg["embeds"] = []any{}
	}
	next := calendarPost{Name: name, Category: cat, Phase: phase, Start: e.Start, End: e.End}
	id, err := d.publishThread(ctx, old.Thread, name, msg, []string{tag}, e.marker(), "", false)
	if err != nil {
		return old, err
	}
	next.Thread = id
	if old.Thread == "" {
		return next, nil
	}
	path := "/channels/" + id
	notice := ""
	switch {
	case old.Thread == "":
	case phase == "Cancelled":
		notice = "This event was cancelled."
	case phase == "Ended":
	case phase == "Live" && old.Phase != "Live":
		notice = "This event is live now. Join from the game."
		if findPlayers != "" {
			notice += "\n" + findPlayers
		}
	case !old.Start.Equal(e.Start) || !old.End.Equal(e.End):
		notice = fmt.Sprintf("Schedule changed · <t:%d:F> – <t:%d:F>", e.Start.Unix(), e.End.Unix())
	}
	if notice != "" {
		if err := d.send(ctx, id, fmt.Sprintf("calendar/%s/%s/%d/%d", e.ID, phase, e.Start.Unix(), e.End.Unix()), notice); err != nil {
			return old, err
		}
	}
	if closing {
		if err := d.call(ctx, "PATCH", path, map[string]any{"archived": true, "locked": true}, nil); err != nil {
			return old, err
		}
	}
	return next, nil
}

func StartFluxerCalendar(ctx context.Context, st *store.Store, pub *publisher.Service, log *slog.Logger, local func(context.Context) FluxCalendarFeed) {
	env := os.Getenv
	if env("PAKKA_FLUXER_CALENDAR") == "" {
		return
	}
	d := &fluxDesk{origin: env("PAKKA_FLUXER_ORIGIN"), token: env("PAKKA_FLUXER_BOT_TOKEN"), guild: env("PAKKA_FLUXER_GUILD"), botID: env("PAKKA_FLUXER_BOT_ID"), forum: env("PAKKA_FLUXER_CALENDAR"), http: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	source := env("PAKKA_FLUXER_CALENDAR_SOURCE")
	if source != "" && source != "chat" && source != "pakka" {
		log.Error("unknown Fluxer calendar source")
		return
	}
	direct := source == "pakka"
	if st == nil || pub == nil || (direct && local == nil) || (!direct && (pub.Config().ChatURL == "" || pub.Config().ChatKey == "")) || d.origin != "https://community.openpak.org" || d.token == "" || !snowID(d.guild) || !snowID(d.botID) || !snowID(d.forum) {
		log.Error("invalid Fluxer calendar configuration")
		return
	}
	cal := fluxCalendar{covers: newForumCovers(env("PAKKA_FLUXER_COVERS")), eventGroups: env("PAKKA_FLUXER_EVENT_GROUPS") == "1", reminders: env("PAKKA_FLUXER_REMINDERS") == "1", desk: d, cfg: pub.Config(), killed: pub.Killed, doc: st.Doc("fluxer-calendar-" + d.guild + "-" + d.forum)}
	if direct {
		// One worker owns the snapshot. Keep game polling at most once
		// per minute while draining pending thread edits every 20 seconds.
		var snapshot FluxCalendarFeed
		cal.direct = func(ctx context.Context) FluxCalendarFeed {
			if time.Since(snapshot.Checked) >= time.Minute || snapshot.Checked.After(time.Now()) {
				snapshot = local(ctx)
			}
			return snapshot
		}
	}
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			if err := cal.tick(ctx, time.Now()); err != nil {
				log.Warn("Fluxer calendar refresh incomplete", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (d *fluxDesk) publishThread(ctx context.Context, saved, name string, msg map[string]any, tags []string, footer, prefix string, reopen bool) (string, error) {
	var thread fluxThread
	created := false
	if saved == "" {
		var active struct{ Threads []fluxThread }
		if err := d.call(ctx, "GET", "/guilds/"+d.guild+"/threads/active", nil, &active); err != nil {
			return "", err
		}
		for _, th := range active.Threads {
			if th.Parent == d.forum && th.Guild == d.guild && th.Type == 11 && snowID(th.ID) && th.Owner == d.botID && th.Name == name {
				// Fluxer has no thread creation nonce. Check the original post
				// before adopting a thread after a lost creation receipt.
				var starter struct {
					Content string
					Embeds  []struct{ Footer struct{ Text string } }
				}
				if err := d.call(ctx, "GET", "/channels/"+th.ID+"/messages/"+th.ID, nil, &starter); err != nil {
					return "", err
				}
				if prefix != "" {
					if !strings.HasPrefix(starter.Content, prefix) {
						continue
					}
				} else if len(starter.Embeds) == 0 || starter.Embeds[0].Footer.Text != footer {
					continue
				}
				thread = th
				break
			}
		}
		if thread.ID == "" {
			created = true
			payload := map[string]any{"name": name, "message": msg, "applied_tags": tags, "auto_archive_duration": 10080}
			if err := d.call(ctx, "POST", "/channels/"+d.forum+"/threads", payload, &thread); err != nil {
				return "", err
			}
		}
	} else {
		if !snowID(saved) {
			return "", errors.New("invalid saved thread")
		}
		if err := d.call(ctx, "GET", "/channels/"+saved, nil, &thread); err != nil {
			return "", err
		}
	}
	if thread.Type != 11 || thread.Parent != d.forum || thread.Guild != d.guild || thread.Owner != d.botID || !snowID(thread.ID) || saved != "" && saved != thread.ID {
		return "", errors.New("publishing thread mismatch")
	}

	if created {
		return thread.ID, nil
	}
	path := "/channels/" + thread.ID
	patch := map[string]any{"name": name, "applied_tags": tags, "archived": false}
	if reopen {
		patch["locked"] = false
	}
	if err := d.call(ctx, "PATCH", path, patch, nil); err != nil {
		return "", err
	}
	if err := d.call(ctx, "PATCH", path+"/messages/"+thread.ID, msg, nil); err != nil {
		return "", err
	}
	return thread.ID, nil
}
