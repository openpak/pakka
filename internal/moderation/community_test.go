package moderation

import (
	"context"
	"errors"
	"testing"
)

func TestCommunityIsolated(t *testing.T) {
	a := Assessment{Flag: true, Category: "spam", Severity: SeverityLow, SuggestedAction: SuggestWarn}
	scr := &fakeScreener{verdict: a}
	dec := &fakeDecider{verdict: a}
	svc := New(Options{Screener: scr, Decider: dec, Log: quiet()})
	for _, want := range []string{"warning_review", "review", "urgent", "clear"} {
		switch want {
		case "review":
			dec.verdict.Flag = false
		case "urgent":
			scr.verdict.Severity = SeverityHigh
		case "clear":
			scr.verdict.Flag = false
		}
		got, err := svc.AssessCommunity(context.Background(), Message{Source: "discord", Gateway: true, GuildID: "fake", Content: "sample"})
		if err != nil || got.Decision != want || got.Remove || got.Ban {
			t.Fatal(got, err)
		}
	}
	if len(svc.cases) != 0 || scr.seen[0].Gateway || scr.seen[0].GuildID != "" || scr.seen[0].Source != "openpak-chat" {
		t.Fatal("crossed transport boundary")
	}
}

func TestCommunityContextPiracyAndRemoval(t *testing.T) {
	req := Assessment{Flag: true, Category: "piracy", Severity: SeverityMedium, SuggestedAction: SuggestWarn}
	dist := Assessment{Flag: true, Category: "piracy", Severity: SeverityHigh, SuggestedAction: SuggestBan}
	scam := Assessment{Flag: true, Category: "scam", Severity: SeverityHigh, SuggestedAction: SuggestBan}

	scr := &fakeScreener{verdict: req}
	dec := &fakeDecider{verdict: req}
	svc := New(Options{Screener: scr, Decider: dec, Log: quiet()})

	// Confirmed piracy request: warning_review + remove, no ban; recent context sanitized.
	got, err := svc.AssessCommunityWithContext(
		context.Background(),
		Message{Source: "discord", Gateway: true, GuildID: "fake", AuthorID: "u1", Content: "", Attachments: []string{"rom.nsp"}},
		[]Message{{Source: "discord", Gateway: true, GuildID: "fake", AuthorID: "u2", Content: "prior message"}},
	)
	if err != nil || got.Decision != "warning_review" || got.Category != "piracy" || !got.Remove || got.Ban {
		t.Fatalf("piracy request: %+v err=%v", got, err)
	}
	if len(scr.context) != 1 || len(scr.context[0]) != 1 || scr.context[0][0].Source != "openpak-chat" || scr.context[0][0].Gateway || scr.context[0][0].GuildID != "" {
		t.Fatalf("context crossed transport boundary: %+v", scr.context)
	}

	// Confirmed piracy distribution: urgent + remove + ban.
	scr.verdict = dist
	dec.verdict = dist
	got, err = svc.AssessCommunityWithContext(context.Background(), Message{AuthorID: "u1", Content: "magnet:?xt=piracy"}, nil)
	if err != nil || got.Decision != "urgent" || got.Category != "piracy" || !got.Remove || !got.Ban {
		t.Fatalf("piracy distribution: %+v err=%v", got, err)
	}

	// Confirmed high-severity non-piracy: urgent + remove, no ban.
	scr.verdict = scam
	dec.verdict = scam
	got, err = svc.AssessCommunityWithContext(context.Background(), Message{AuthorID: "u1", Content: "phishing"}, nil)
	if err != nil || got.Decision != "urgent" || got.Category != "scam" || !got.Remove || got.Ban {
		t.Fatalf("high severity scam: %+v err=%v", got, err)
	}

	// Decider error must never set Remove or Ban.
	dec.err = errors.New("offline")
	got, err = svc.AssessCommunityWithContext(context.Background(), Message{AuthorID: "u1", Content: "uncertain"}, nil)
	if err != nil || got.Decision != "urgent" || got.Remove || got.Ban {
		t.Fatalf("unconfirmed error set remove/ban: %+v err=%v", got, err)
	}
}

func TestCommunitySelfHarmClearedDropsUrgentFlag(t *testing.T) {
	sh := Assessment{Flag: true, Category: "self_harm", Severity: SeverityHigh, SuggestedAction: SuggestNone}
	scr := &fakeScreener{verdict: sh}
	dec := &fakeDecider{verdict: Assessment{Flag: false, Severity: SeverityNone, Category: "none", SuggestedAction: SuggestNone}}
	svc := New(Options{Screener: scr, Decider: dec, Log: quiet()})

	got, err := svc.AssessCommunityWithContext(context.Background(), Message{AuthorID: "u1", Content: "me voy a dar un tiro"}, nil)
	if err != nil || got.Decision != "clear" || got.Remove || got.Ban {
		t.Fatalf("cleared self_harm = %+v err=%v", got, err)
	}

	dec.err = errors.New("offline")
	got, err = svc.AssessCommunityWithContext(context.Background(), Message{AuthorID: "u1", Content: "me voy a dar un tiro"}, nil)
	if err != nil || got.Decision != "urgent" || got.Remove || got.Ban {
		t.Fatalf("decider error self_harm = %+v err=%v", got, err)
	}
}
