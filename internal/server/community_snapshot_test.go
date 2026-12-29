package server

import (
	"encoding/json"
	"os"
	"pakka/internal/discord"
	"path/filepath"
	"testing"
	"time"
)

func TestCommunitySnapshot(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	e := discord.FluxEvent{ID: "cup", Title: "Race", Game: "Kart", Start: now, End: now.Add(time.Hour)}
	removed := e
	removed.ID = "removed"
	feed := discord.FluxCalendarFeed{Checked: now, Events: []discord.FluxEvent{e, e, removed}, Cancelled: []string{"removed"}}
	for _, n := range []int{1, 1, 0} {
		if err := saveSchedule(dir, feed); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "calendar.json"))
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			calendarFeed
			Complete *bool
		}
		if json.Unmarshal(b, &result) != nil || result.Complete == nil || *result.Complete == feed.Incomplete || result.Events == nil || len(result.Events) != n || n > 0 && result.Events[0].ID != "cup" {
			t.Fatal(string(b))
		}
		if feed.Incomplete {
			feed.Cancelled = append(feed.Cancelled, "cup")
		}
		feed.Incomplete = !feed.Incomplete
	}
}
