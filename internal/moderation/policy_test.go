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
	notices                            []Notice
	until                              time.Time
	deleted, banned, unbanned, actions []string
	dmFail, timeoutFail, deleteFail    bool
	banFail, unbanFail, staff          bool
}

func (d *fakeDelivery) Notice(_ Case, n Notice) error {
	if d.dmFail {
		return errors.New("DM disabled")
	}
	d.notices = append(d.notices, n)
	d.actions = append(d.actions, "notice")
	return nil
}
func (d *fakeDelivery) Until(Case) (time.Time, error) { return d.until, nil }
func (d *fakeDelivery) SetUntil(_ Case, t time.Time) error {
	if d.timeoutFail {
		return errors.New("permissions")
	}
	d.until = t
	d.actions = append(d.actions, "timeout")
	return nil
}
func (d *fakeDelivery) DeleteMessage(c Case) error {
	if d.deleteFail {
		return errors.New("permissions")
	}
	d.deleted = append(d.deleted, c.MessageID)
	d.actions = append(d.actions, "delete")
	return nil
}
func (d *fakeDelivery) Ban(c Case, reason string) error {
	if d.banFail {
		return errors.New("permissions")
	}
	d.banned = append(d.banned, c.AuthorID+":"+reason)
	d.actions = append(d.actions, "ban")
	return nil
}
func (d *fakeDelivery) Unban(c Case) error {
	if d.unbanFail {
		return errors.New("permissions")
	}
	d.unbanned = append(d.unbanned, c.AuthorID)
	d.actions = append(d.actions, "unban")
	return nil
}
func (d *fakeDelivery) IsStaff(Case) bool { return d.staff }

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

func TestPiracyWarnDeleteAndRepeatBan(t *testing.T) {
	p, d, now := setupPolicy(t)
	verdict := Assessment{Flag: true, Severity: SeverityMedium, Category: "piracy", SuggestedAction: SuggestWarn, Language: "es"}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: verdict}, Decider: &fakeDecider{verdict: verdict}, Log: quiet()})

	// First piracy request: deleted + warned.
	c1 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "m1", Content: "donde descargo juegos gratis", Timestamp: *now})
	if c1 == nil || !c1.Deleted || c1.Status != StatusWarned || !c1.Strike || c1.Language != "es" || len(d.deleted) != 1 || len(d.notices) != 1 || !d.notices[0].Deleted {
		t.Fatalf("first piracy request: c=%+v deleted=%v notices=%+v", c1, d.deleted, d.notices)
	}

	// Burst within 5 minutes: message is deleted, no repeat ban or extra strike.
	*now = now.Add(2 * time.Minute)
	c2 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "m2", Content: "y algun sitio de roms", Timestamp: *now})
	if c2 == nil || !c2.Deleted || c2.Status != StatusOpen || c2.Strike || len(d.deleted) != 2 || len(d.banned) != 0 || len(d.notices) != 1 {
		t.Fatalf("burst piracy request: c=%+v deleted=%v banned=%v", c2, d.deleted, d.banned)
	}

	// Repeat piracy outside 5m window: deleted + DM + auto-banned.
	*now = now.Add(6 * time.Minute)
	c3 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "m3", Content: "pasen link para nsp", Timestamp: *now})
	if c3 == nil || !c3.Deleted || c3.Status != StatusBanned || !c3.Strike || len(d.banned) != 1 || len(d.notices) != 2 || !d.notices[1].Banned || !d.notices[1].RepeatPiracy {
		t.Fatalf("repeat piracy request: c=%+v banned=%v notices=%+v", c3, d.banned, d.notices)
	}

	// Moderator reverses auto-ban -> unbans user.
	rev, err := svc.Review(c3.ID, "reverse", "mod1")
	if err != nil || rev.Status != StatusReversed || len(d.unbanned) != 1 || !d.notices[2].Reversed || !d.notices[2].Banned {
		t.Fatalf("reverse auto-ban: rev=%+v err=%v unbanned=%v", rev, err, d.unbanned)
	}
}

func TestPiracyDistributionImmediateBanEvenWithDMFailure(t *testing.T) {
	p, d, now := setupPolicy(t)
	warnVerdict := Assessment{Flag: true, Severity: SeverityLow, Category: "spam", SuggestedAction: SuggestWarn}
	distVerdict := Assessment{Flag: true, Severity: SeverityHigh, Category: "piracy", SuggestedAction: SuggestBan, Language: "pt"}
	scr := &fakeScreener{verdict: warnVerdict}
	dec := &fakeDecider{verdict: warnVerdict}
	svc := New(Options{Policy: p, Store: p.Store, Screener: scr, Decider: dec, Log: quiet()})

	// Prior spam strike 1 minute ago must not block immediate piracy distribution ban.
	if c := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "s1", Content: "spam msg", Timestamp: *now}); c == nil || c.Status != StatusWarned {
		t.Fatalf("initial spam warn: %+v", c)
	}
	*now = now.Add(time.Minute)
	d.actions = nil
	scr.verdict = distVerdict
	dec.verdict = distVerdict
	c := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "p1", Content: "SECRET_RAW_TEXT magnet:?xt=piracy", Timestamp: *now})
	if c == nil || !c.Deleted || c.Status != StatusBanned || len(d.banned) != 1 {
		t.Fatalf("distribution ban failed: %+v banned=%v", c, d.banned)
	}
	if strings.Join(d.actions, ",") != "delete,notice,ban" {
		t.Fatalf("action order = %v", d.actions)
	}
	if strings.Contains(d.banned[0], "SECRET_RAW_TEXT") {
		t.Fatalf("raw message leaked into ban audit reason: %q", d.banned[0])
	}

	// Failed DM must not block a piracy distribution ban for another user.
	d.dmFail = true
	cFail := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "9", MessageID: "p2", Content: "baixe aqui roms gratis", Timestamp: *now})
	if cFail == nil || !cFail.Deleted || cFail.Status != StatusBanned || !strings.Contains(cFail.ResolutionNote, "DM failed") {
		t.Fatalf("dm-fail distribution ban: %+v", cFail)
	}
}

func TestPiracyDistributionBanFailureStaysOpen(t *testing.T) {
	p, d, now := setupPolicy(t)
	d.banFail = true
	dist := Assessment{Flag: true, Severity: SeverityHigh, Category: "piracy", SuggestedAction: SuggestBan}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: dist}, Decider: &fakeDecider{verdict: dist}, Log: quiet()})

	c := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "p1", Content: "here is the game nsp", Timestamp: *now})
	if c == nil || !c.Deleted || c.Status != StatusOpen || c.Strike || len(d.banned) != 0 || !strings.Contains(c.PolicyNote, "Review required") {
		t.Fatalf("ban failure case: %+v", c)
	}
	_, r, err := p.load(*c)
	if err != nil || r.Pending != nil {
		t.Fatalf("expected cleared Pending after ban failure: err=%v pending=%+v", err, r.Pending)
	}
}

func TestHighSeverityNonPiracyAutoDeletesWithoutBan(t *testing.T) {
	p, d, now := setupPolicy(t)
	scam := Assessment{Flag: true, Severity: SeverityHigh, Category: "scam", SuggestedAction: SuggestBan}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: scam}, Decider: &fakeDecider{verdict: scam}, Log: quiet()})

	c := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "sc1", Content: "free nitro phishing link", Timestamp: *now})
	if c == nil || !c.Deleted || c.Status != StatusOpen || c.Strike || len(d.deleted) != 1 || len(d.banned) != 0 || !strings.Contains(c.PolicyNote, "Message deleted.") {
		t.Fatalf("high severity non-piracy: %+v deleted=%v banned=%v", c, d.deleted, d.banned)
	}
}

func TestUnconfirmedFlagsNeverAutoDeleteOrBan(t *testing.T) {
	p, d, now := setupPolicy(t)
	dist := Assessment{Flag: true, Severity: SeverityHigh, Category: "piracy", SuggestedAction: SuggestBan}
	dec := &fakeDecider{err: errors.New("offline")}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: dist}, Decider: dec, Log: quiet()})

	c := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "u1", Content: "ambiguous nsp question", Timestamp: *now})
	if c == nil || c.Confirmed || c.Deleted || c.Status != StatusOpen || len(d.deleted) != 0 || len(d.banned) != 0 || len(d.notices) != 0 {
		t.Fatalf("decider error triggered enforcement: %+v", c)
	}

	// Decider clearing a piracy false positive (e.g. Switch Patcher NSP) drops the case completely.
	dec.err = nil
	dec.verdict = Assessment{Flag: false, Severity: SeverityNone, Category: "none", SuggestedAction: SuggestNone}
	if cleared := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "u2", Content: "where do I get the switch patcher nsp", Timestamp: now.Add(time.Minute)}); cleared != nil {
		t.Fatalf("expected piracy false positive to be dropped, got %+v", cleared)
	}
}

func TestStaffAuthorNeverAutoEnforced(t *testing.T) {
	p, d, now := setupPolicy(t)
	dist := Assessment{Flag: true, Severity: SeverityHigh, Category: "piracy", SuggestedAction: SuggestBan}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: dist}, Decider: &fakeDecider{verdict: dist}, Log: quiet()})

	c1 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "mod1", AuthorStaff: true, MessageID: "st1", Content: "example piracy policy sample", Timestamp: *now})
	if c1 == nil || c1.Deleted || c1.Status != StatusOpen || len(d.deleted) != 0 || len(d.banned) != 0 {
		t.Fatalf("staff flag enforced via AuthorStaff: %+v", c1)
	}

	d.staff = true
	c2 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "owner1", MessageID: "st2", Content: "example piracy policy sample", Timestamp: now.Add(time.Minute)})
	if c2 == nil || c2.Deleted || c2.Status != StatusOpen || len(d.deleted) != 0 || len(d.banned) != 0 {
		t.Fatalf("staff flag enforced via Delivery.IsStaff: %+v", c2)
	}
}

func TestReversedPiracyWarningDoesNotTriggerRepeatBan(t *testing.T) {
	p, d, now := setupPolicy(t)
	req := Assessment{Flag: true, Severity: SeverityMedium, Category: "piracy", SuggestedAction: SuggestWarn}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: req}, Decider: &fakeDecider{verdict: req}, Log: quiet()})

	c1 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "r1", Content: "piracy question", Timestamp: *now})
	if c1 == nil || c1.Status != StatusWarned {
		t.Fatalf("c1 = %+v", c1)
	}
	if _, err := svc.Review(c1.ID, "reverse", "mod1"); err != nil {
		t.Fatalf("reverse failed: %v", err)
	}
	*now = now.Add(10 * time.Minute)
	c2 := svc.Process(context.Background(), Message{Gateway: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "r2", Content: "second piracy question", Timestamp: *now})
	if c2 == nil || c2.Status != StatusWarned || len(d.banned) != 0 {
		t.Fatalf("expected warning rather than repeat ban after reversal: c2=%+v banned=%v", c2, d.banned)
	}
}
