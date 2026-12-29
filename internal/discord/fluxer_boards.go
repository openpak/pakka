// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"pakka/internal/tickets"
)

type fluxNetwork struct {
	Total, Down int
	Networks    []struct {
		Title     string
		Total, Up int
	}
	Issues []struct{ Network, Name string }
}

func boardLabel(s string) string {
	// Only display labels. No mentions, links, markdown, or embedded lines.
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" /+’'&():-.,", r) {
			return r
		}
		return ' '
	}, s)
	label := []rune(strings.Join(strings.Fields(s), " "))
	return string(label[:min(72, len(label))])
}

func boardLines(header string, lines []string) string {
	var b strings.Builder
	b.WriteString(header)
	for i, line := range lines {
		if b.Len()+len(line) > 1860 {
			fmt.Fprintf(&b, "\n… and %d more", len(lines)-i)
			break
		}
		b.WriteString("\n" + line)
	}
	return b.String()
}

func networkCards(v fluxNetwork) (string, string) {
	const unavailable = "Check results unavailable. Network health is unknown."
	if v.Total <= 0 || v.Down < 0 || v.Down > v.Total || len(v.Issues) != v.Down {
		return unavailable, unavailable
	}
	total, down := 0, 0
	var lines, issues []string
	for _, n := range v.Networks {
		if n.Total < 0 || n.Up < 0 || n.Up > n.Total || boardLabel(n.Title) == "" {
			return unavailable, unavailable
		}
		total += n.Total
		down += n.Total - n.Up
		icon := "🟢"
		if n.Total == 0 {
			icon = "⚪"
		} else if n.Up < n.Total {
			icon = "🟠"
		}
		lines = append(lines, fmt.Sprintf("%s  **%s**  ·  %d/%d", icon, boardLabel(n.Title), n.Up, n.Total))
	}
	if total != v.Total || down != v.Down {
		return unavailable, unavailable
	}
	for _, issue := range v.Issues {
		issues = append(issues, fmt.Sprintf("• **%s**  ·  %s", boardLabel(issue.Network), boardLabel(issue.Name)))
	}
	headline := "All checks passing"
	alerts := fmt.Sprintf("No active alerts  ·  %d checks passing", total)
	if down > 0 {
		headline = fmt.Sprintf("%d of %d checks failing", down, total)
		alerts = boardLines(headline, issues)
	}
	return boardLines(headline, lines), alerts
}

func lobbyCard(v tickets.LobbyBoard) string {
	const unavailable = "Lobby data unavailable. Try again shortly."
	if v.Total <= 0 || v.Responding <= 0 || v.Responding > v.Total || len(v.Games) > v.Responding {
		return unavailable
	}
	sort.SliceStable(v.Games, func(i, j int) bool { return v.Games[i].Rooms > v.Games[j].Rooms })
	var lines []string
	count := 0
	for _, g := range v.Games {
		if g.Rooms < 1 || g.Players < g.Rooms || g.Capacity < g.Players || boardLabel(g.Title) == "" {
			return unavailable
		}
		count += g.Rooms
		unit := "rooms"
		if g.Rooms == 1 {
			unit = "room"
		}
		lines = append(lines, fmt.Sprintf("**%s**\n%d %s  ·  %d/%d seats occupied", boardLabel(g.Title), g.Rooms, unit, g.Players, g.Capacity))
	}
	headline := fmt.Sprintf("%d public rooms", count)
	if count == 1 {
		headline = "1 public room"
	}
	if count == 0 {
		headline = "No occupied public rooms reported"
	}
	return boardLines(fmt.Sprintf("%s  ·  %d/%d servers responding\n", headline, v.Responding, v.Total), lines)
}

type fluxBoards struct {
	desk      *fluxDesk
	site      *tickets.Client
	developer string
	channels  map[string]string
	messages  map[string]string
}

func (b *fluxBoards) checkChannel(ctx context.Context, name, id string) error {
	var c fluxThread
	if err := b.desk.call(ctx, "GET", "/channels/"+id, nil, &c); err != nil {
		return err
	}
	invalid := errors.New("dashboard channel policy mismatch")
	matches := c.Name == name || (name == "status" && c.Name == "📡・status")
	if c.Guild != b.desk.guild || c.ID != id || !matches || c.Type != 0 {
		return invalid
	}
	required := uint64(2048)
	if name == "alerts" {
		required = 1024
	}
	locked := false
	for _, p := range c.Permissions {
		allow, ea := strconv.ParseUint(p.Allow, 10, 64)
		deny, ed := strconv.ParseUint(p.Deny, 10, 64)
		if ea != nil || ed != nil || !snowID(p.ID) || (p.Type != 0 && p.Type != 1) {
			return invalid
		}
		if p.ID == b.desk.guild {
			locked = p.Type == 0 && deny&required != 0 && allow&required == 0
		}
		staff := p.Type == 0 && (p.ID == b.developer || p.ID == b.desk.admin)
		bot := p.Type == 1 && p.ID == b.desk.botID
		if name == "alerts" && allow&1024 != 0 && !staff && !bot {
			return invalid
		}
	}
	if !locked {
		return invalid
	}
	return nil
}

// Dedicated channels. Recover the original card after a restart without
// touching other messages. Do not post over an inaccessible or busy history.
func (b *fluxBoards) publish(ctx context.Context, name, body string, now time.Time) error {
	id := b.channels[name]
	if err := b.checkChannel(ctx, name, id); err != nil {
		return err
	}
	var msgs []fluxMessage
	expected := b.messages[name]
	if expected != "" {
		// A configured card is edit-only. Deletion or loss of access must never
		// turn a scheduled refresh into a new post.
		var m fluxMessage
		if err := b.desk.call(ctx, "GET", "/channels/"+id+"/messages/"+expected, nil, &m); err != nil {
			return err
		}
		if m.ID != expected {
			return errors.New("dashboard message mismatch")
		}
		msgs = []fluxMessage{m}
	} else {
		var err error
		msgs, err = b.desk.messages(ctx, id, "")
		if err != nil {
			return err
		}
	}
	prefix := "## " + map[string]string{"status": "OpenPak network", "lobbies": "Game lobbies", "alerts": "Active alerts"}[name] + "\n"
	content := prefix + body + "\n\nChecked " + now.UTC().Format("02 Jan 2006 · 15:04 UTC")
	for _, m := range msgs {
		if m.Author.ID != b.desk.botID || !m.Author.Bot || m.Webhook != "" || !strings.HasPrefix(m.Content, prefix) || !snowID(m.ID) {
			continue
		}
		if content == m.Content {
			return nil
		}
		return b.desk.call(ctx, "PATCH", "/channels/"+id+"/messages/"+m.ID, map[string]any{"content": content, "allowed_mentions": map[string]any{"parse": []string{}}}, nil)
	}
	if len(msgs) != 0 {
		return errors.New("expected empty dashboard channel")
	}
	return b.desk.send(ctx, id, "board-"+name, content)
}

func (b *fluxBoards) health(ctx context.Context) fluxNetwork {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://status.openpak.org/api/status", nil)
	res, err := b.desk.http.Do(req)
	if err != nil {
		return fluxNetwork{}
	}
	defer res.Body.Close()
	var n fluxNetwork
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&n) != nil {
		return fluxNetwork{}
	}
	return n
}

func (b *fluxBoards) refresh(ctx context.Context, log *slog.Logger) {
	now := time.Now()
	status, alerts := networkCards(b.health(ctx))
	cards := map[string]string{"status": status, "alerts": alerts}
	if b.channels["lobbies"] != "" {
		v, e := b.site.LobbyBoard(ctx)
		if e != nil {
			v = tickets.LobbyBoard{}
		}
		cards["lobbies"] = lobbyCard(v)
	}
	for name := range b.channels {
		if err := b.publish(ctx, name, cards[name], now); err != nil {
			log.Warn("Fluxer dashboard unavailable", "channel", name, "err", err)
		}
	}
}

func StartFluxerBoards(ctx context.Context, site *tickets.Client, log *slog.Logger) {
	env := os.Getenv
	d := &fluxDesk{origin: env("PAKKA_FLUXER_ORIGIN"), token: env("PAKKA_FLUXER_BOT_TOKEN"), guild: env("PAKKA_FLUXER_GUILD"), admin: env("PAKKA_FLUXER_ADMIN_ROLE"), botID: env("PAKKA_FLUXER_BOT_ID"), http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b := &fluxBoards{desk: d, site: site, developer: env("PAKKA_FLUXER_DEV_ROLE"), channels: map[string]string{}, messages: map[string]string{}}
	for _, name := range []string{"status", "alerts", "lobbies"} {
		id := env("PAKKA_FLUXER_" + strings.ToUpper(name))
		if id == "" {
			continue
		}
		if d.origin != "https://community.openpak.org" || d.token == "" || !snowID(id) || !snowID(d.guild) || !snowID(d.botID) || (name == "alerts" && (!snowID(b.developer) || !snowID(d.admin) || b.developer == d.guild || d.admin == d.guild)) || (name == "lobbies" && (site == nil || site.BaseURL == "" || site.Key == "")) {
			log.Error("Invalid Fluxer dashboard configuration", "channel", name)
			continue
		}
		message := env("PAKKA_FLUXER_" + strings.ToUpper(name) + "_MESSAGE")
		if message != "" && !snowID(message) {
			log.Error("Invalid Fluxer dashboard message", "channel", name)
			continue
		}
		b.messages[name] = message
		b.channels[name] = id
	}
	if len(b.channels) == 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			b.refresh(ctx, log)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
