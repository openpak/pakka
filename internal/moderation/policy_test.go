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

func TestBotSpamEscalation1d7dBanAndReversal(t *testing.T) {
	p, d, now := setupPolicy(t)
	verdict := Assessment{Flag: true, Severity: SeverityMedium, Category: "bot_spam", SuggestedAction: SuggestSilence, Language: "tr"}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: verdict}, Decider: &fakeDecider{verdict: verdict}, Log: quiet()})

	// 1st offence: message deleted, localized DM sent, 1-day timeout applied.
	c1 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "spammer",
		MessageID: "bs1", BotChannelKind: "help", TargetsBot: true, Content: "@Pakka spam 1", Timestamp: *now,
	})
	if c1 == nil || !c1.Deleted || c1.Status != StatusSilenced || !c1.Strike || c1.Language != "tr" {
		t.Fatalf("1st bot_spam offence: %+v", c1)
	}
	if !d.until.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("1st bot_spam timeout = %v, want %v", d.until, now.Add(24*time.Hour))
	}
	if len(d.notices) != 1 || !d.notices[0].BotSpam || d.notices[0].BotSpamOffence != 1 || d.notices[0].Next != 24*time.Hour || !d.notices[0].Deleted {
		t.Fatalf("1st bot_spam notice: %+v", d.notices)
	}

	// Same spam burst 2 minutes later: message is still deleted, no escalation to 7d.
	*now = now.Add(2 * time.Minute)
	cBurst := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "spammer",
		MessageID: "bs2", BotChannelKind: "help", TargetsBot: true, Content: "@Pakka spam 2", Timestamp: *now,
	})
	if cBurst == nil || !cBurst.Deleted || cBurst.Strike || len(d.banned) != 0 || !d.until.Equal(now.Add(24*time.Hour-2*time.Minute)) {
		t.Fatalf("burst bot_spam should delete without escalating: %+v until=%v", cBurst, d.until)
	}

	// 2nd offence after 1-day timeout expires (even with DMs disabled): 7-day timeout applied.
	*now = now.Add(25 * time.Hour)
	d.dmFail = true
	c2 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "spammer",
		MessageID: "bs3", BotChannelKind: "help", TargetsBot: true, Content: "@Pakka spam repeat", Timestamp: *now,
	})
	if c2 == nil || !c2.Deleted || c2.Status != StatusSilenced || !c2.Strike || !strings.Contains(c2.ResolutionNote, "7-day") || !strings.Contains(c2.ResolutionNote, "DM failed") {
		t.Fatalf("2nd bot_spam offence: %+v", c2)
	}
	if !d.until.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("2nd bot_spam timeout = %v, want %v", d.until, now.Add(7*24*time.Hour))
	}
	if len(d.banned) != 0 {
		t.Fatalf("2nd offence should not ban yet: %v", d.banned)
	}

	// Message during active 7-day timeout: grouped, no ban.
	*now = now.Add(24 * time.Hour)
	cDuring := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "spammer",
		MessageID: "bs4", BotChannelKind: "help", TargetsBot: true, Content: "@Pakka spam during timeout", Timestamp: *now,
	})
	if cDuring == nil || cDuring.Strike || len(d.banned) != 0 {
		t.Fatalf("message during timeout should not escalate: %+v banned=%v", cDuring, d.banned)
	}

	// 3rd offence after 7-day timeout expires: auto-ban (DM before ban).
	*now = now.Add(7 * 24 * time.Hour)
	d.dmFail = false
	d.actions = nil
	c3 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "spammer",
		MessageID: "bs5", BotChannelKind: "help", TargetsBot: true, Content: "@Pakka spam 3rd time", Timestamp: *now,
	})
	if c3 == nil || !c3.Deleted || c3.Status != StatusBanned || !c3.Strike || !strings.Contains(c3.ResolutionNote, "Repeat bot spam auto-ban") {
		t.Fatalf("3rd bot_spam offence: %+v", c3)
	}
	if len(d.banned) != 1 || !strings.Contains(d.banned[0], "repeat bot spam") {
		t.Fatalf("expected repeat bot spam ban, got %v", d.banned)
	}
	if strings.Join(d.actions, ",") != "delete,notice,ban" {
		t.Fatalf("expected delete -> notice -> ban order, got %v", d.actions)
	}
	lastNotice := d.notices[len(d.notices)-1]
	if !lastNotice.Banned || !lastNotice.BotSpam || lastNotice.BotSpamOffence != 3 {
		t.Fatalf("unexpected ban notice: %+v", lastNotice)
	}

	// Human moderator reverses the 3rd-offence ban: user is unbanned.
	rev, err := svc.Review(c3.ID, "reverse", "mod1")
	if err != nil || rev.Status != StatusReversed || len(d.unbanned) != 1 || d.unbanned[0] != "spammer" {
		t.Fatalf("reverse bot_spam ban: rev=%+v err=%v unbanned=%v", rev, err, d.unbanned)
	}
}

func TestBotSpamReversalShortensTimeoutFailedTimeoutAndWindowExpiry(t *testing.T) {
	p, d, now := setupPolicy(t)
	verdict := Assessment{Flag: true, Severity: SeverityMedium, Category: "bot_spam", SuggestedAction: SuggestSilence}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: verdict}, Decider: &fakeDecider{verdict: verdict}, Log: quiet()})

	// 1st offence -> 1d timeout -> reversed while active -> timeout lifted.
	c1 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u1",
		MessageID: "b1", BotChannelKind: "help", Content: "@Pakka spam", Timestamp: *now,
	})
	if c1 == nil || c1.Status != StatusSilenced || !d.until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("c1=%+v until=%v", c1, d.until)
	}
	rev1, err := svc.Review(c1.ID, "reverse", "mod1")
	if err != nil || rev1.Status != StatusReversed || !d.until.IsZero() {
		t.Fatalf("reverse c1: rev=%+v err=%v until=%v", rev1, err, d.until)
	}

	// Next offence after reversal starts fresh at 1 day (not 7 days).
	*now = now.Add(10 * time.Minute)
	c2 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u1",
		MessageID: "b2", BotChannelKind: "help", Content: "@Pakka spam", Timestamp: *now,
	})
	if c2 == nil || c2.Status != StatusSilenced || !d.until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("after reversal should be 1d: c2=%+v until=%v", c2, d.until)
	}

	// 2nd active offence -> 7d timeout; reversing c2 while c3 is active shortens timeout from 7d to 1d.
	*now = now.Add(25 * time.Hour)
	c3 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u1",
		MessageID: "b3", BotChannelKind: "help", Content: "@Pakka spam 2", Timestamp: *now,
	})
	if c3 == nil || c3.Status != StatusSilenced || !d.until.Equal(now.Add(7*24*time.Hour)) {
		t.Fatalf("c3=%+v until=%v", c3, d.until)
	}
	if _, err := svc.Review(c2.ID, "reverse", "mod1"); err != nil {
		t.Fatalf("reverse c2 failed: %v", err)
	}
	if !d.until.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("reversing c2 should downgrade active 7d timeout to 1d: got %v want %v", d.until, now.Add(24*time.Hour))
	}

	// Failed timeout on a separate user leaves case open and does NOT count toward 7d escalation.
	d.until = time.Time{}
	d.timeoutFail = true
	cf := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u2",
		MessageID: "bf1", BotChannelKind: "help", Content: "@Pakka spam", Timestamp: *now,
	})
	if cf == nil || cf.Status != StatusOpen || !strings.Contains(cf.ResolutionNote, "Timeout failed") {
		t.Fatalf("failed timeout case: %+v", cf)
	}
	d.timeoutFail = false
	*now = now.Add(10 * time.Minute)
	cf2 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u2",
		MessageID: "bf2", BotChannelKind: "help", Content: "@Pakka spam", Timestamp: *now,
	})
	if cf2 == nil || cf2.Status != StatusSilenced || !d.until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("failed timeout should not escalate next offence to 7d: cf2=%+v until=%v", cf2, d.until)
	}

	// 90-day rolling window expiry: after >90 days, offence resets to 1-day timeout.
	*now = now.Add(91 * 24 * time.Hour)
	cf3 := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u2",
		MessageID: "bf3", BotChannelKind: "help", Content: "@Pakka spam after 91d", Timestamp: *now,
	})
	if cf3 == nil || cf3.Status != StatusSilenced || !d.until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("expired 90d window should apply 1d timeout: cf3=%+v until=%v", cf3, d.until)
	}
}

func TestBotSpamStaffExemptAndDeciderClearDropsCase(t *testing.T) {
	p, d, now := setupPolicy(t)
	verdict := Assessment{Flag: true, Severity: SeverityMedium, Category: "bot_spam", SuggestedAction: SuggestSilence}
	dec := &fakeDecider{verdict: Assessment{Flag: false, Severity: SeverityNone, Category: "none", SuggestedAction: SuggestNone}}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: verdict}, Decider: dec, Log: quiet()})

	// Decider clearing a bot_spam false positive drops the case cleanly.
	if cleared := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "u1",
		MessageID: "bc1", BotChannelKind: "help", Content: "@Pakka follow-up logs", Timestamp: *now,
	}); cleared != nil {
		t.Fatalf("expected decider-cleared bot_spam to be dropped, got %+v", cleared)
	}

	// Staff author is never auto-deleted or timed out even on confirmed bot_spam.
	dec.verdict = verdict
	cs := svc.Process(context.Background(), Message{
		Gateway: true, Source: "discord", GuildID: "1", RoomID: "help", AuthorID: "mod1", AuthorStaff: true,
		MessageID: "bc2", BotChannelKind: "help", Content: "@Pakka test", Timestamp: now.Add(time.Minute),
	})
	if cs == nil || cs.Deleted || cs.Status != StatusOpen || len(d.deleted) != 0 || !d.until.IsZero() {
		t.Fatalf("staff author should be exempt: %+v until=%v", cs, d.until)
	}
}

func TestReviewOnlyNeverEnforces(t *testing.T) {
	p, d, now := setupPolicy(t)
	flag := Assessment{Flag: true, Severity: SeverityHigh, Category: "piracy", SuggestedAction: SuggestBan}
	svc := New(Options{Policy: p, Store: p.Store, Screener: &fakeScreener{verdict: flag}, Decider: &fakeDecider{verdict: flag}, Log: quiet()})
	c := svc.Process(context.Background(), Message{Gateway: true, ReviewOnly: true, Source: "discord", GuildID: "1", RoomID: "3", AuthorID: "2", MessageID: "st1", Content: "synthetic policy sample", Timestamp: *now})
	if c == nil || c.Status != StatusOpen || c.Deleted || c.Strike || len(d.deleted)+len(d.banned) != 0 {
		t.Fatalf("restricted message enforced: %+v", c)
	}
}
