package moderation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"pakka/internal/store"
)

type fakeDelivery struct {
	notices             []Notice
	until               time.Time
	dmFail, timeoutFail bool
}

func (d *fakeDelivery) Notice(_ Case, n Notice) error {
	if d.dmFail {
		return errors.New("DM disabled")
	}
	d.notices = append(d.notices, n)
	return nil
}
func (d *fakeDelivery) Until(Case) (time.Time, error) { return d.until, nil }
func (d *fakeDelivery) SetUntil(_ Case, t time.Time) error {
	if d.timeoutFail {
		return errors.New("permissions")
	}
	d.until = t
	return nil
}

func setupPolicy(t *testing.T) (*Policy, *fakeDelivery, *time.Time) {
	t.Helper()
	st, err := store.OpenFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	now := start
	d := &fakeDelivery{}
	return &Policy{Guild: "1", Start: start, Delivery: d, Store: st, clock: func() time.Time { return now }}, d, &now
}
func incident(i int, at time.Time) Case {
	id := fmt.Sprint(i)
	return Case{Source: "discord", Status: StatusOpen, ID: id, GuildID: "1", RoomID: fmt.Sprint(i % 2), AuthorID: "2", MessageID: id, SentAt: at}
}
func TestPolicyCyclesAndReversal(t *testing.T) {
	p, d, now := setupPolicy(t)
	var c Case
	for i := 1; i <= 27; i++ {
		c = incident(i, *now)
		if err := p.warn(&c, "Pakka", *now); err != nil {
			t.Fatal(i, err)
		}
		n := d.notices[i-1]
		want := time.Duration(0)
		if i%3 == 0 {
			want = time.Hour
		}
		if i%9 == 0 {
			want = 24 * time.Hour
		}
		if n.Next != want || n.Review != (i == 27) || (c.Status == StatusOpen) != (i == 27) {
			t.Fatalf("%d: %+v %+v", i, n, c)
		}
		if i < 27 {
			*now = now.Add(want + 6*time.Minute)
		}
	}
	if err := p.reverse(&c, "mod"); err != nil || !d.until.IsZero() {
		t.Fatalf("reverse: %v %v", err, d.until)
	}
	if err := p.reverse(&c, "mod"); err == nil {
		t.Fatal("repeated reversal")
	}
}
func TestRollingBoundaries(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		days int
		want time.Duration
	}{{14, 0}, {30, time.Hour}, {90, 24 * time.Hour}} {
		for _, offset := range []time.Duration{0, time.Millisecond} {
			first := at.Add(-time.Duration(tc.days)*24*time.Hour + offset)
			s := counters{warnings: []time.Time{first, at}}
			if tc.days >= 30 {
				s.warnings[0] = at
				s.hours = []time.Time{first, at}
			}
			if tc.days == 90 {
				s.hours[0] = at
				s.days = []time.Time{first, at}
			}
			n := s.add(at, 24*time.Hour)
			if offset == 0 && (n.Next != tc.want || n.Review) {
				t.Fatal(tc, n)
			}
			if offset > 0 && (tc.days == 90 && !n.Review || tc.days < 90 && n.Next <= tc.want) {
				t.Fatal(tc, n)
			}
		}
	}
}
func TestFailedDeliveryDuplicateAndBurst(t *testing.T) {
	p, d, now := setupPolicy(t)
	c := incident(1, *now)
	d.dmFail = true
	if p.warn(&c, "Pakka", *now) == nil || c.Strike {
		t.Fatal("counted failed DM")
	}
	d.dmFail = false
	if err := p.warn(&c, "mod", *now); err != nil {
		t.Fatal(err)
	}
	if p.warn(&c, "mod", *now) == nil {
		t.Fatal("duplicate")
	}
	if p.reverse(&c, "mod") == nil {
		t.Fatal("self review")
	}
	for _, i := range []int{2, 3, 4, 5} {
		*now = now.Add(4 * time.Minute)
		c = incident(i, *now)
		if p.warn(&c, "Pakka", *now) == nil {
			t.Fatal("burst")
		}
	}
	for _, i := range []int{6, 7} {
		*now = now.Add(6 * time.Minute)
		c = incident(i, *now)
		d.timeoutFail = true
		if err := p.warn(&c, "Pakka", *now); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.notices) != 3 || !strings.Contains(c.ResolutionNote, "failed") {
		t.Fatal(c)
	}
	_, r, _ := p.load(c)
	s, _ := r.replay()
	if len(s.hours) != 0 {
		t.Fatal("counted failed timeout")
	}
}
func TestAutomaticWarningGate(t *testing.T) {
	p, d, now := setupPolicy(t)
	verdict := Assessment{Flag: true, Severity: SeverityLow, Category: "spam", SuggestedAction: SuggestWarn}
	dec := &fakeDecider{verdict: verdict}
	opts := Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: verdict}, Decider: dec, Log: quiet()}
	m := Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "4", Content: "example spam", Timestamp: now.Add(-time.Second)}
	run := func() { New(opts).Process(context.Background(), m) }
	run()
	m.Timestamp = *now
	m.Gateway = false
	run()
	m.Gateway = true
	dec.err = errors.New("offline")
	run()
	dec.err = nil
	dec.verdict.Flag = false
	run()
	if len(d.notices) > 0 {
		t.Fatal("untrusted, old or unconfirmed notice")
	}
	dec.verdict = verdict
	run()
	run()
	if len(d.notices) != 1 {
		t.Fatal("restart duplicate or missed start", d.notices)
	}
}

func TestSimultaneousThirdStrikeAndRestart(t *testing.T) {
	p, d, now := setupPolicy(t)
	opts := Options{Policy: p, Store: p.Store, Log: quiet()}
	svc := New(opts)
	for i := 1; i <= 2; i++ {
		c := incident(i, *now)
		if err := p.warn(&c, "Pakka", *now); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(6 * time.Minute)
	}
	svc.cases = []Case{incident(3, *now), incident(4, *now)}
	svc.rebuildIndexLocked()
	done := make(chan error, 2)
	for _, id := range []string{"3", "4"} {
		go func() { _, err := svc.Review(id, "warn", "staff"); done <- err }()
	}
	a, b := <-done, <-done
	if (a == nil) == (b == nil) || len(d.notices) != 3 || !d.until.Equal(now.Add(time.Hour)) {
		t.Fatal(a, b, d.notices, d.until)
	}
	restored := New(opts)
	if len(restored.List(false, 10)) != 2 {
		t.Fatal("missing saved cases")
	}
	*now = now.Add(6 * time.Minute)
	c := incident(5, *now)
	if p.warn(&c, "staff", *now) == nil {
		t.Fatal("warned during timeout")
	}
}
