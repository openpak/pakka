package moderation

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type fakeScreener struct {
	verdict Assessment
	err     error
	seen    []Message
	context [][]Message
}

func (f *fakeScreener) ModelName() string { return "fast-monitor" }
func (f *fakeScreener) Screen(_ context.Context, msg Message, recent []Message) (Assessment, error) {
	f.seen = append(f.seen, msg)
	f.context = append(f.context, recent)
	return f.verdict, f.err
}

type fakeDecider struct {
	verdict Assessment
	err     error
	calls   int
}

func (f *fakeDecider) ModelName() string { return "strong-decider" }
func (f *fakeDecider) Decide(_ context.Context, _ Message, _ []Message, _ Assessment) (Assessment, error) {
	f.calls++
	return f.verdict, f.err
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestTwoTierConfirmationAndFalsePositiveFilter(t *testing.T) {
	scr := &fakeScreener{verdict: Assessment{
		Flag: true, Severity: SeverityMedium, Category: "harassment",
		Reason: "looks abusive", SuggestedAction: SuggestSilence,
	}}
	// First: decider clears false positive -> no case created.
	decClear := &fakeDecider{verdict: Assessment{Flag: false, Severity: SeverityNone, Category: "none", SuggestedAction: SuggestNone}}
	var flagged []Case
	svc := New(Options{
		Screener: scr, Decider: decClear, Log: quiet(),
		OnFlag: func(c Case) (string, string, error) {
			flagged = append(flagged, c)
			return "ch1", "m1", nil
		},
	})
	if c := svc.Process(context.Background(), Message{Source: "discord", GuildID: "g1", RoomID: "r1", AuthorID: "u1", Content: "you totally wrecked me lol"}); c != nil {
		t.Fatalf("expected cleared flag, got %+v", c)
	}
	if len(flagged) != 0 || decClear.calls != 1 {
		t.Fatalf("flagged=%d decCalls=%d", len(flagged), decClear.calls)
	}

	// Second: decider confirms and escalates -> case created and notified.
	decConfirm := &fakeDecider{verdict: Assessment{
		Flag: true, Severity: SeverityHigh, Category: "harassment",
		Reason: "Direct threat against another player.", SuggestedAction: SuggestBan,
	}}
	svc2 := New(Options{
		Screener: scr, Decider: decConfirm, Log: quiet(),
		Redact: func(s string) string { return strings.ReplaceAll(s, "10.0.0.1", "[redacted]") },
		OnFlag: func(c Case) (string, string, error) {
			flagged = append(flagged, c)
			return "modch", "modmsg", nil
		},
	})
	// Prime context with an earlier benign message.
	scr.verdict = Assessment{Flag: false}
	svc2.Process(context.Background(), Message{Source: "discord", GuildID: "g1", RoomID: "r1", AuthorID: "u2", Content: "good game"})
	scr.verdict = Assessment{Flag: true, Severity: SeverityMedium, Category: "harassment", Reason: "threat", SuggestedAction: SuggestSilence}
	c := svc2.Process(context.Background(), Message{Source: "discord", GuildID: "g1", RoomID: "r1", AuthorID: "u1", Content: "threat at 10.0.0.1"})
	if c == nil {
		t.Fatal("expected confirmed case")
	}
	if !c.Confirmed || c.Severity != SeverityHigh || c.SuggestedAction != SuggestBan {
		t.Fatalf("unexpected case: %+v", c)
	}
	if strings.Contains(c.Excerpt, "10.0.0.1") {
		t.Errorf("excerpt was not redacted: %q", c.Excerpt)
	}
	if c.MonitorModel != "fast-monitor" || c.DecisionModel != "strong-decider" {
		t.Errorf("models = %q / %q", c.MonitorModel, c.DecisionModel)
	}
	if len(scr.context[len(scr.context)-1]) != 1 {
		t.Errorf("expected 1 context message, got %d", len(scr.context[len(scr.context)-1]))
	}
	stored, ok := svc2.Get(c.ID)
	if !ok || stored.ReviewChannelID != "modch" || stored.ReviewMessageID != "modmsg" {
		t.Fatalf("stored case = %+v (ok=%v)", stored, ok)
	}

	// Cooldown prevents duplicate spam from same author in same room.
	if dup := svc2.Process(context.Background(), Message{Source: "discord", GuildID: "g1", RoomID: "r1", AuthorID: "u1", Content: "another bad msg"}); dup != nil {
		t.Fatalf("expected cooldown suppression, got %+v", dup)
	}

	// Resolve case.
	res, err := svc2.Resolve(c.ID, StatusSilenced, "mod42", "1h timeout")
	if err != nil || res.Status != StatusSilenced || res.ResolvedBy != "mod42" {
		t.Fatalf("resolve: %+v %v", res, err)
	}
	if _, err := svc2.Resolve(c.ID, StatusDismissed, "mod99", ""); !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("expected ErrAlreadyResolved, got %v", err)
	}
	if open := svc2.List(true, 10); len(open) != 0 {
		t.Fatalf("expected 0 open cases, got %d", len(open))
	}
}

func TestDeciderErrorFallsBackToScreener(t *testing.T) {
	scr := &fakeScreener{verdict: Assessment{
		Flag: true, Severity: SeverityMedium, Category: "scam",
		Reason: "phishing link", SuggestedAction: SuggestBan,
	}}
	dec := &fakeDecider{err: errors.New("timeout")}
	svc := New(Options{Screener: scr, Decider: dec, Cooldown: time.Minute, Log: quiet()})
	c := svc.Process(context.Background(), Message{Source: "player-chat", RoomID: "conv1", AuthorID: "acct1", Content: "free nitro click here"})
	if c == nil || c.Confirmed || c.Category != "scam" {
		t.Fatalf("expected fallback unconfirmed case, got %+v", c)
	}
}

func TestAttachmentOnlyScreeningAndMultilingualClip(t *testing.T) {
	scr := &fakeScreener{verdict: Assessment{
		Flag: true, Severity: SeverityHigh, Category: "piracy",
		Reason: "Commercial game NSP attachment.", SuggestedAction: SuggestBan, Language: "JA-jp",
	}}
	dec := &fakeDecider{verdict: scr.verdict}
	svc := New(Options{Screener: scr, Decider: dec, Log: quiet()})

	// Attachment-only message with empty text must still be screened.
	c := svc.Process(context.Background(), Message{
		Source: "discord", GuildID: "g1", RoomID: "r1", AuthorID: "u1",
		Content: "", Attachments: []string{"Super_Mario_Game_0100.nsp"},
	})
	if c == nil || c.Category != "piracy" || c.Language != "ja" || !strings.Contains(c.Excerpt, "Super_Mario_Game_0100.nsp") {
		t.Fatalf("attachment case = %+v", c)
	}
	if normalizeLanguage("zh_CN") != "zh" || normalizeLanguage("spanish") != "" {
		t.Fatalf("unexpected language normalization")
	}
	multi := strings.Repeat("あ", 50)
	clipped := clip(multi, 10)
	if !utf8.ValidString(clipped) || len([]rune(clipped)) != 11 {
		t.Fatalf("invalid UTF-8 clip: %q", clipped)
	}
}

type fakeContextDecider struct {
	verdict     Assessment
	err         error
	calls       int
	lastMsg     Message
	lastWindow  ContextWindow
	lastInitial Assessment
}

func (f *fakeContextDecider) ModelName() string { return "strong-context-decider" }
func (f *fakeContextDecider) Decide(ctx context.Context, msg Message, recent []Message, initial Assessment) (Assessment, error) {
	return f.DecideWithContext(ctx, msg, ContextWindow{Before: recent}, initial)
}
func (f *fakeContextDecider) DecideWithContext(_ context.Context, msg Message, around ContextWindow, initial Assessment) (Assessment, error) {
	f.calls++
	f.lastMsg = msg
	f.lastWindow = around
	f.lastInitial = initial
	return f.verdict, f.err
}

func TestPiracyPromptExcludesModsAndSysPatchTroubleshooting(t *testing.T) {
	for _, prompt := range []string{openPakDomainContext, monitorSystemPrompt, decisionSystemPrompt} {
		for _, want := range []string{"sys-patch", "sigpatches", "mods", "ROM hacks"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt missing exclusion %q", want)
			}
		}
		if strings.Contains(prompt, "piracy sigpatches") {
			t.Fatalf("prompt must not trigger piracy on sigpatches alone")
		}
	}
}

func TestSelfHarmPromptCoversEuphemismsAndNonPunitiveDistress(t *testing.T) {
	for _, prompt := range []string{monitorSystemPrompt, decisionSystemPrompt} {
		for _, want := range []string{"self_harm", "me voy a dar un tiro", "keep yourself safe"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt missing self_harm guidance %q", want)
			}
		}
	}
	if !strings.Contains(decisionSystemPrompt, "BEFORE") || !strings.Contains(decisionSystemPrompt, "AFTER") {
		t.Fatalf("decision prompt must instruct reviewing BEFORE and AFTER context")
	}
	if !strings.Contains(decisionSystemPrompt, `NEVER recommend "warn"`) {
		t.Fatalf("decision prompt must prohibit punitive warnings for personal distress")
	}
}

func TestSelfHarmContextExpansionAndClear(t *testing.T) {
	scr := &fakeScreener{verdict: Assessment{
		Flag:            true,
		Severity:        SeverityHigh,
		Category:        "self_harm",
		Reason:          "Ambiguous self-harm phrase.",
		SuggestedAction: SuggestWarn,
	}}
	dec := &fakeContextDecider{verdict: Assessment{
		Flag:            false,
		Severity:        SeverityNone,
		Category:        "none",
		SuggestedAction: SuggestNone,
	}}

	var fetchedAfter time.Duration
	var fetchCalls int
	now := time.Now().UTC()
	var flagged int
	svc := New(Options{
		Policy:               &Policy{Guild: "g1", Start: now.Add(-time.Hour)},
		Screener:             scr,
		Decider:              dec,
		SelfHarmContextDelay: 25 * time.Millisecond,
		FetchContext: func(_ context.Context, msg Message) (ContextWindow, error) {
			fetchCalls++
			fetchedAfter = time.Since(msg.Timestamp)
			return ContextWindow{
				Before: []Message{{AuthorID: "u2", MessageID: "m9", Content: "se me cerró el juego otra vez"}},
				RepliedTo: &Message{
					AuthorID:  "u2",
					MessageID: "m8",
					Content:   "otra vez falló el jefe final?",
				},
				After: []Message{{AuthorID: "u1", MessageID: "m11", Content: "xd ya cargó"}},
			}, nil
		},
		OnFlag: func(Case) (string, string, error) {
			flagged++
			return "rev", "m", nil
		},
		Log: quiet(),
	})

	msg := Message{
		Gateway:          true,
		Source:           "discord",
		GuildID:          "g1",
		RoomID:           "r1",
		MessageID:        "m10",
		ReplyToMessageID: "m8",
		AuthorID:         "u1",
		Content:          "me voy a dar un tiro",
		Timestamp:        now,
	}
	if c := svc.Process(context.Background(), msg); c != nil {
		t.Fatalf("expected cleared self_harm false positive, got %+v", c)
	}
	if fetchCalls != 1 || fetchedAfter < 20*time.Millisecond {
		t.Fatalf("expected delayed FetchContext (>=20ms), calls=%d elapsed=%v", fetchCalls, fetchedAfter)
	}
	if dec.calls != 1 || len(dec.lastWindow.Before) != 1 || dec.lastWindow.RepliedTo == nil || dec.lastWindow.RepliedTo.MessageID != "m8" || len(dec.lastWindow.After) != 1 {
		t.Fatalf("unexpected context window passed to decider: calls=%d window=%+v", dec.calls, dec.lastWindow)
	}
	if flagged != 0 {
		t.Fatalf("cleared self_harm leaked %d review notifications", flagged)
	}
}

func TestSelfHarmContextFallbackUsesInMemoryAfterHistory(t *testing.T) {
	scr := &fakeScreener{verdict: Assessment{Flag: false}}
	dec := &fakeContextDecider{verdict: Assessment{
		Flag:            false,
		Severity:        SeverityNone,
		Category:        "none",
		SuggestedAction: SuggestNone,
	}}
	var svc *Service
	svc = New(Options{
		Screener: scr,
		Decider:  dec,
		FetchContext: func(_ context.Context, _ Message) (ContextWindow, error) {
			// Simulate a follow-up message entering the room while context fetch ran.
			scr.verdict = Assessment{Flag: false}
			svc.Process(context.Background(), Message{
				Source:    "openpak-chat",
				RoomID:    "r1",
				MessageID: "m3",
				AuthorID:  "u2",
				Content:   "lol just reset the run",
				Timestamp: time.Now().UTC(),
			})
			return ContextWindow{}, errors.New("fetch unavailable")
		},
		Log: quiet(),
	})

	svc.Process(context.Background(), Message{
		Source:    "openpak-chat",
		RoomID:    "r1",
		MessageID: "m1",
		AuthorID:  "u2",
		Content:   "died right before the save point",
		Timestamp: time.Now().UTC(),
	})

	scr.verdict = Assessment{
		Flag:            true,
		Severity:        SeverityMedium,
		Category:        "self_harm",
		SuggestedAction: SuggestNone,
	}
	if c := svc.Process(context.Background(), Message{
		Source:    "openpak-chat",
		RoomID:    "r1",
		MessageID: "m2",
		AuthorID:  "u1",
		Content:   "kill me",
		Timestamp: time.Now().UTC(),
	}); c != nil {
		t.Fatalf("expected cleared case, got %+v", c)
	}
	if dec.calls != 1 {
		t.Fatalf("decider calls = %d, want 1", dec.calls)
	}
	if len(dec.lastWindow.Before) != 1 || dec.lastWindow.Before[0].MessageID != "m1" {
		t.Fatalf("Before = %+v, want [m1]", dec.lastWindow.Before)
	}
	if len(dec.lastWindow.After) != 1 || dec.lastWindow.After[0].MessageID != "m3" {
		t.Fatalf("After = %+v, want [m3]", dec.lastWindow.After)
	}
}

func TestForgetPlayerDiscardsQueuedWork(t *testing.T) {
	f := &fakeScreener{}
	s := New(Options{Screener: f})
	msg := Message{Source: "player-chat", RoomID: "room", AuthorID: "account", Content: "hello"}
	s.Process(context.Background(), msg)
	if !s.Submit(msg) {
		t.Fatal("not queued")
	}
	s.ForgetPlayer("account", "")
	s.Process(context.Background(), <-s.queue)
	if len(s.history) != 0 || len(f.seen) != 1 || len(s.pending) != 0 {
		t.Fatal("context survived deletion")
	}
}
