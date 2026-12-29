package server

import (
	"context"
	"encoding/json"
	"os"
	"pakka/internal/discord"
	"path/filepath"
	"time"
)

// PublishCalendar writes public event fields only, independent of forum threads.
func (s *Server) PublishCalendar(ctx context.Context, dir string) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
		feed := s.FluxerCalendar(attempt)
		if attempt.Err() == nil {
			if err := saveSchedule(dir, feed); err != nil {
				s.log.Warn("Community calendar write failed", "error", err)
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func saveSchedule(dir string, feed discord.FluxCalendarFeed) error {
	out := struct {
		Checked  time.Time       `json:"checked"`
		Complete bool            `json:"complete"`
		Events   []calendarEntry `json:"events"`
	}{feed.Checked, !feed.Incomplete, []calendarEntry{}}
	seen := map[string]bool{}
	for _, id := range feed.Cancelled {
		seen[id] = true
	}
	for _, e := range feed.Events {
		if seen[e.ID] || e.ID == "" || e.Title == "" || e.Start.IsZero() || !e.End.After(e.Start) || !e.End.After(feed.Checked) {
			continue
		}
		seen[e.ID] = true
		detail := e.Detail
		if e.Code != "" {
			detail = "Tournament code " + e.Code + "\n" + detail
		}
		out.Events = append(out.Events, calendarEntry{ID: e.ID, Game: e.Game, Title: e.Title, Detail: detail, Start: e.Start, End: e.End})
	}
	f, err := os.CreateTemp(dir, ".calendar-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(out)
	if err == nil {
		err = f.Chmod(0644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "calendar.json"))
}
