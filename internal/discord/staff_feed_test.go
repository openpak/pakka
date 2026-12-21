package discord

import (
	"os"
	"pakka/internal/config"
	"pakka/internal/moderation"
	"pakka/internal/store"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommunityStaffRouting(t *testing.T) {
	st := store.MustFiles(t.TempDir())
	cfg := config.Config{LogOpsChannel: "ops", LogModChannel: "ops", AlertsChannel: "alert", ModReviewChannel: "review"}
	f, err := NewStaffFeed(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	dest := &fakeSender{}
	s := Redacting(staffSender{dest, f}, "hiddenvalue")
	for _, ch := range []string{"ops", "alert", "review", "public"} {
		if _, err := s.ChannelMessageSend(ch, "hiddenvalue test@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	b := testBot()
	b.staffFeed = f
	b.modReviewChannel = "review"
	b.modExec = sessionModExecutor{}
	c := moderation.Case{ID: "case-1", Status: moderation.StatusOpen, Reason: "raw excerpt"}
	c.ReviewChannelID, c.ReviewMessageID, err = b.postModReview(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Status = moderation.StatusReversed
	b.updateReview(c)
	r := sessionTriageReplier{feed: f}
	id, err := r.PostStaff("alert", "before", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.UpdateStaff("alert", id, "after", nil); err != nil {
		t.Fatal(err)
	}
	f, err = NewStaffFeed(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	events := f.Events()
	if len(dest.posts) != 1 || len(events) != 5 || events[0].Message != "after" || !strings.Contains(events[1].Message, "reversed") || events[2].Stream != "moderation" || events[3].Stream != "alerts" || events[4].Stream != "logs" {
		t.Fatalf("%v %v", dest.posts, events)
	}
	for _, e := range events {
		for _, bad := range []string{"hiddenvalue", "example.com", "raw excerpt"} {
			if strings.Contains(e.Message, bad) {
				t.Fatal(e)
			}
		}
	}
}

func TestStaffStorageFailureNeverFallsBack(t *testing.T) {
	dir := t.TempDir()
	st := store.MustFiles(dir)
	f, err := NewStaffFeed(st, config.Config{AlertsChannel: "alerts"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(dir, "community-staff.json"), 0700); err != nil {
		t.Fatal(err)
	}
	dest := &fakeSender{}
	s := staffSender{dest, f}
	if _, err = s.ChannelMessageSend("alerts", "notice"); err == nil || len(dest.posts) > 0 || len(f.Events()) > 0 {
		t.Fatal("failed write escaped")
	}
}
