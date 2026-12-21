package discord

import (
	"testing"
	"time"
)

func TestStreamFreshness(t *testing.T) {
	w := &LogWatcher{}
	w.ExpectHosts([]string{"games"})
	if w.Streams(time.Now())["games"].State != "waiting" {
		t.Fatal("missing initial state")
	}
	w.Handle([]byte(`{"_HOSTNAME":"games","_SYSTEMD_UNIT":"openpak-capacity.service","MESSAGE":"invalid"}`))
	if w.Streams(time.Now().Add(time.Hour))["games"].State != "stale" {
		t.Fatal("bad record counted")
	}
	w.Handle([]byte(`{"_HOSTNAME":"games","_SYSTEMD_UNIT":"openpak-capacity.service","MESSAGE":"capacity ok root free=50GiB available=77%"}`))
	if w.Streams(time.Now())["games"].State != "fresh" {
		t.Fatal("valid record ignored")
	}
}

func TestIncidentWindow(t *testing.T) {
	m := testMonitor(map[string]bool{}, &fakeAnnouncer{})
	m.SetDownAfter(2)
	target := m.targets[0]
	m.transition(target, true, "")
	m.baselined = true
	m.transition(target, false, "")
	if m.Snapshot()[0].ConfirmedDown {
		t.Fatal("one miss is not an incident")
	}
	m.transition(target, false, "")
	got := m.Snapshot()[0]
	if !got.ConfirmedDown || got.LastOK.IsZero() {
		t.Fatal(got)
	}
	m.transition(target, true, "")
	if m.Snapshot()[0].ConfirmedDown {
		t.Fatal("recovered incident still active")
	}
}
