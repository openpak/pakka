// SPDX-License-Identifier: AGPL-3.0-only
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"pakka/internal/discord"
)

// FluxerCalendar projects public fields only. Keep the existing event IDs so
// switching sources updates the same threads and preserves reminder markers.
func (s *Server) FluxerCalendar(ctx context.Context) discord.FluxCalendarFeed {
	now := time.Now().UTC()
	feed := s.calendar(ctx)
	out := discord.FluxCalendarFeed{Incomplete: feed.incomplete, Checked: now, Cancelled: feed.Cancelled, Events: []discord.FluxEvent{}}
	for _, e := range feed.Events {
		if !strings.HasPrefix(e.ID, "special/") || len(e.ID) > 64 || len(e.Detail) > 512 || !e.End.After(now) {
			continue
		}
		switch e.Game {
		case "Splatoon", "Splatoon 2", "Splatoon 3", "ARMS", "Tetris 99", "Pokémon Scarlet & Violet":
			out.Events = append(out.Events, discord.FluxEvent{ID: e.ID, Game: e.Game, Title: e.Title, Detail: e.Detail, Start: e.Start, End: e.End})
		}
	}
	for _, source := range []struct{ key, game string }{
		{"PAKKA_FLUXER_MK8_ORIGIN", "Mario Kart 8 · Wii U"},
		{"PAKKA_FLUXER_MK8D_ORIGIN", "Mario Kart 8 Deluxe · Switch"},
		{"PAKKA_FLUXER_S3_ORIGIN", "Splatoon 3"},
	} {
		origin := os.Getenv(source.key)
		if origin == "" {
			continue
		}
		events, ok := publicGameEvents(ctx, origin, source.game, now)
		if !ok {
			out.Incomplete = true
			if s.log != nil {
				s.log.Warn("Fluxer calendar source unavailable", "game", source.game)
			}
			continue
		}
		out.Events = append(out.Events, events...)
	}
	return out
}

func publicGameEvents(ctx context.Context, origin, game string, now time.Time) ([]discord.FluxEvent, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, false
	}
	path := "/api/v1/tournaments?official=true&limit=20"
	if game == "Splatoon 3" {
		path = "/api/v1/schedule.json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(origin, "/")+path, nil)
	if err != nil {
		return nil, false
	}
	client := http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil || len(raw) >= 2<<20 {
		return nil, false
	}
	var events []discord.FluxEvent
	if game == "Splatoon 3" {
		var schedule struct {
			Game string
			Vs   []struct {
				Start, End time.Time
				Modes      []struct {
					Kind   string
					Rule   string `json:"rule_name"`
					Stages []int
				}
			}
		}
		if json.Unmarshal(raw, &schedule) != nil || schedule.Game != "s3" || schedule.Vs == nil {
			return nil, false
		}
		for _, slot := range schedule.Vs {
			if slot.Start.IsZero() || !slot.End.After(slot.Start) || !slot.End.After(now) || slot.Start.After(now.Add(6*time.Hour)) {
				continue
			}
			var lines []string
			for _, m := range slot.Modes {
				if len(m.Stages) != 2 {
					continue
				}
				kind := rotationKinds[m.Kind]
				rule := rotationRules[strings.ToLower(m.Rule)]
				if kind == "" || rule == "" {
					continue
				}
				lines = append(lines, fmt.Sprintf("%s · %s · %s / %s", kind, rule, rotationStage(m.Stages[0]), rotationStage(m.Stages[1])))
				if len(lines) == 7 {
					break
				}
			}
			if len(lines) > 0 {
				events = append(events, discord.FluxEvent{ID: fmt.Sprintf("s3/%d", slot.Start.Unix()), Game: game, Title: "Stage rotation", Detail: strings.Join(lines, "\n"), Start: slot.Start, End: slot.End})
			}
		}
		return events, true
	}
	var cups struct {
		Items []struct {
			ID         uint32
			Official   bool
			Name       string
			Start, End time.Time
			Code       string  `json:"community_code"`
			Scores     []int64 `json:"team_scores"`
		}
	}
	if json.Unmarshal(raw, &cups) != nil || cups.Items == nil {
		return nil, false
	}
	for _, cup := range cups.Items {
		if !cup.Official || cup.ID == 0 || cup.Start.IsZero() || !cup.End.After(cup.Start) || !cup.End.After(now) || len(cup.Name) > 180 || len(cup.Code) > 32 {
			continue
		}
		e := discord.FluxEvent{ID: fmt.Sprintf("%s/%d", game, cup.ID), Game: game, Title: cup.Name, Code: cup.Code, Start: cup.Start, End: cup.End}
		if len(cup.Scores) >= 2 {
			e.Detail = fmt.Sprintf("Team scores · %d – %d", cup.Scores[0], cup.Scores[1])
		}
		events = append(events, e)
	}
	return events, true
}

// Match OpenSplat's Splatoon 3 versus labels (splatnet/locales/en_US.json).
// OpenSplat hides the synthetic "league" row. Only separately scheduled
// Challenge slots from projectCalendar represent playable events.
var rotationKinds = map[string]string{
	"regular":        "Regular Battle",
	"bankara_series": "Anarchy (Series)",
	"bankara_open":   "Anarchy (Open)",
	"x":              "X Battle",
}

var rotationRules = map[string]string{
	"turf_war":      "Turf War",
	"splat_zones":   "Splat Zones",
	"tower_control": "Tower Control",
	"rainmaker":     "Rainmaker",
	"clam_blitz":    "Clam Blitz",
}

var rotationStages = map[int]string{
	1:  "Scorch Gorge",
	2:  "Eeltail Alley",
	3:  "Hagglefish Market",
	4:  "Undertow Spillway",
	5:  "Um’ami Ruins",
	6:  "Mincemeat Metalworks",
	7:  "Brinewater Springs",
	8:  "Barnacle & Dime",
	9:  "Flounder Heights",
	10: "Hammerhead Bridge",
	11: "Museum d’Alfonsino",
	12: "Mahi-Mahi Resort",
	13: "Inkblot Art Academy",
	14: "Sturgeon Shipyard",
	15: "MakoMart",
	16: "Wahoo World",
	17: "Humpback Pump Track",
	18: "Manta Maria",
	19: "Crableg Capital",
	20: "Shipshape Cargo Co.",
	21: "Robo ROM-en",
	22: "Bluefin Depot",
	23: "Marlin Airport",
	24: "Lemuria Hub",
	25: "Grand Splatlands Bowl",
	26: "Urchin Underpass",
}

func rotationStage(id int) string {
	if name := rotationStages[id]; name != "" {
		return name
	}
	return fmt.Sprintf("Stage #%d", id)
}
