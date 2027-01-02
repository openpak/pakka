package discord

import (
	"log/slog"
	"pakka/internal/store"
	"strings"
	"testing"
)

func TestStaffConversationScopesAndRestart(t *testing.T) {
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	trigger := &fakeAssistT3Trigger{}
	load := func() *TriageMonitor {
		tm := &TriageMonitor{t3: trigger, store: st, log: slog.Default(), bugs: map[string]TriageBugReport{}, inFlight: map[string]bool{}}
		tm.loadBugs()
		tm.loadStaffThreads()
		return tm
	}
	tm := load()
	for range 2 {
		if err := tm.OpenActivity(t.Context(), "activity-a", "Failure", "check account@example.org", "user", true); err != nil {
			t.Fatal(err)
		}
	}
	if trigger.opens != 1 || strings.Contains(trigger.lastOpenRep.Content, "@example.org") {
		t.Fatal("delivery or redaction failed")
	}
	if _, err := tm.PostT3Followup("activity-a", "Review completed"); err != nil {
		t.Fatal(err)
	}
	tm.RecordDraft(77, "Test", "summary", "response")
	id, err := tm.RecordQuestion("owner", "", "Question", "Answer")
	if err != nil {
		t.Fatal(err)
	}
	tm = load()
	check := func(access StaffAccess, id string, count int) []StaffThread {
		t.Helper()
		rows, err := tm.StaffThreads(access, id)
		if err != nil || len(rows) != count {
			t.Fatal(len(rows), err)
		}
		return rows
	}
	check(StaffAccess{Actor: "other", Services: true}, "", 0)
	check(StaffAccess{Actor: "other", Tickets: true}, "draft-77", 1)
	check(StaffAccess{Actor: "owner"}, id, 1)
	if _, err := tm.RecordQuestion("other", id, "no", "no"); err == nil {
		t.Fatal("foreign conversation")
	}
	rows := check(StaffAccess{Services: true, Admin: true}, "activity-a", 1)
	if rows[0].ThreadID != "thr-42" || len(rows[0].Messages) != 2 {
		t.Fatal("missing callback or receipt")
	}
}
