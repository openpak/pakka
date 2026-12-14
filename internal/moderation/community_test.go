package moderation

import (
	"context"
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
		if err != nil || got.Decision != want {
			t.Fatal(got, err)
		}
	}
	if len(svc.cases) != 0 || scr.seen[0].Gateway || scr.seen[0].GuildID != "" || scr.seen[0].Source != "openpak-chat" {
		t.Fatal("crossed transport boundary")
	}
}
