package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"pakka/internal/liveevents"
	"pakka/internal/splatfest"
)

// Project only calendar fields. Operational snapshots include private
// metadata, backend errors and statistics that must never reach chat.
type calendarEntry struct {
	ID     string    `json:"id"`
	Game   string    `json:"game"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
}
type calendarFeed struct {
	incomplete bool
	Cancelled  []string        `json:"cancelled,omitempty"`
	Events     []calendarEntry `json:"events"`
	Offline    []string        `json:"offline"`
}

func (s *Server) communityCalendar(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.modIngestKey == "" || subtle.ConstantTimeCompare([]byte(s.modIngestKey), []byte(r.Header.Get("X-Internal-Key"))) != 1 {
		writeError(w, 401, "unauthorized")
		return
	}
	writeJSON(w, 200, s.calendar(r.Context()))
}

func (s *Server) calendar(parent context.Context) calendarFeed {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	var fests splatfest.Snapshot
	var kinds map[string]liveevents.KindStatus
	var wg sync.WaitGroup
	if s.splatfest != nil {
		wg.Go(func() { fests, _ = s.splatfest.Snapshot(ctx, "") })
	}
	if s.events != nil {
		kinds = s.events.CalendarKinds(ctx)
	}
	wg.Wait()
	feed := projectCalendar(time.Now().UTC(), fests.Games, kinds)
	if s.officialEvents != nil {
		now := time.Now().UTC()
		for _, ev := range s.officialEvents.CalendarEntries(now) {
			if ev.ID == "" || !ev.End.After(now) || !ev.End.After(ev.Start) || len(ev.Title) > 240 {
				continue
			}
			feed.Events = append(feed.Events, calendarEntry{
				ID:     calendarKey("official", ev.ID),
				Game:   ev.Game,
				Title:  ev.Title,
				Detail: ev.Detail,
				Start:  ev.Start,
				End:    ev.End,
			})
		}
		slices.SortFunc(feed.Events, func(a, b calendarEntry) int { return strings.Compare(a.ID, b.ID) })
	}
	if s.splatfest == nil {
		feed.Offline = append(feed.Offline, "Splatfests")
	}
	if s.events == nil {
		feed.Offline = append(feed.Offline, "Special events")
	}
	return feed
}

func calendarKey(kind, id string) string {
	sum := sha256.Sum256([]byte(kind + "/" + id))
	return fmt.Sprintf("special/%x", sum[:16])
}

func projectCalendar(now time.Time, games map[string]splatfest.GameSnapshot, kinds map[string]liveevents.KindStatus) calendarFeed {
	feed := calendarFeed{Events: []calendarEntry{}}
	seen := map[string]bool{}
	add := func(kind, id, game, title, detail string, start, end *time.Time) {
		if id == "" || start == nil || end == nil || start.IsZero() || !end.After(*start) || !end.After(now) || len(title) > 240 {
			return
		}
		key := calendarKey(kind, id)
		if seen[key] {
			return
		}
		seen[key] = true
		feed.Events = append(feed.Events, calendarEntry{key, game, title, detail, *start, *end})
	}
	for key, game := range map[string]string{"s1": "Splatoon", "s2": "Splatoon 2", "s3": "Splatoon 3"} {
		g := games[key]
		if g.Configured && !g.Reachable {
			feed.incomplete = true
			feed.Offline = append(feed.Offline, game+" Splatfests")
		}
		for _, f := range g.Fests {
			if f.Phase == "cancelled" || f.Phase == "canceled" {
				if f.ID != "" {
					feed.Cancelled = append(feed.Cancelled, calendarKey(key, f.ID))
				}
				continue
			}
			title := "Splatfest"
			if f.Title != "" && f.Title != game+" Splatfest" && f.Title != "alpha vs bravo vs charlie" && !strings.HasPrefix(f.Title, "Splatfest") {
				title += " · " + f.Title
			}
			detail := ""
			if f.Mid != nil && f.Start != nil && f.End != nil && f.Mid.After(*f.Start) && f.Mid.Before(*f.End) {
				detail = "Halftime · " + f.Mid.UTC().Format("2 Jan 2006, 15:04 UTC")
			}
			add(key, f.ID, game, title, detail, f.Start, f.End)
		}
	}
	for kind, src := range kinds {
		if src.Configured && !src.Reachable {
			feed.incomplete = true
			feed.Offline = append(feed.Offline, src.Label)
		}
		for _, e := range src.Events {
			if e.Phase == "cancelled" || e.Phase == "canceled" {
				if e.ID != "" {
					feed.Cancelled = append(feed.Cancelled, calendarKey(kind, e.ID))
					if kind == liveevents.KindS3Challenge {
						for _, slot := range e.Slots {
							feed.Cancelled = append(feed.Cancelled, calendarKey(kind, fmt.Sprintf("%s/%d", e.ID, slot.Start.Unix())))
						}
					}
				}
				continue
			}
			game, title := "Splatoon 3", e.Title
			switch kind {
			case liveevents.KindS3BigRun, liveevents.KindS3EggstraWork:
			case liveevents.KindS3Challenge:
				title = "Challenge · " + e.Title
				// The event window includes breaks. Only its slots are playable.
				if e.ID == "" || e.Start == nil || e.End == nil {
					continue
				}
				detail := challengeDetail(e)
				for _, slot := range e.Slots {
					if slot.Start.Before(*e.Start) || slot.End.After(*e.End) {
						continue
					}
					add(kind, fmt.Sprintf("%s/%d", e.ID, slot.Start.Unix()), game, title, detail, &slot.Start, &slot.End)
				}
				continue
			case liveevents.KindArmsPartyCrash:
				game, title = "ARMS", "Party Crash · "+e.Title
			case liveevents.KindSVTeraRaid:
				game, title = "Pokémon Scarlet & Violet", "Tera Raid Battle"
			case liveevents.KindT99MaximusCup:
				game, title = "Tetris 99", "Maximus Cup"
			default:
				continue
			}
			if title == "" {
				title = src.Label
			}
			add(kind, e.ID, game, title, "", e.Start, e.End)
		}
	}
	slices.SortFunc(feed.Events, func(a, b calendarEntry) int { return strings.Compare(a.ID, b.ID) })
	slices.Sort(feed.Offline)
	return feed
}

// The events feed uses numeric rules. A missing rule is different from Turf War (0).
func challengeDetail(e liveevents.EventSummary) string {
	rules := [...]string{"turf_war", "splat_zones", "tower_control", "rainmaker", "clam_blitz"}
	var parts []string
	if rule := e.ChallengeRule; rule != nil && *rule >= 0 && *rule < len(rules) {
		parts = append(parts, rotationRules[rules[*rule]])
	}
	if pair := e.ChallengeStages; len(pair) == 2 && pair[0] != pair[1] && pair[0] > 0 && pair[1] > 0 {
		parts = append(parts, rotationStage(pair[0])+" / "+rotationStage(pair[1]))
	}
	return strings.Join(parts, " · ")
}
