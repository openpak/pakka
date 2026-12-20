package moderation

import (
	"strings"
	"testing"
	"time"
)

func TestModerationPromptsKeepIdentityLocal(t *testing.T) {
	msg := Message{
		Source:      "player-chat",
		RoomID:      "private-room",
		RoomName:    "private-name",
		AuthorID:    "private-id",
		AuthorName:  "private-user",
		Content:     "hello Bearer alpha.beta-test==",
		Attachments: []string{"secret-someone@example.org.nsp"},
	}
	previous := msg
	previous.AuthorName = ""
	previous.Content = "contact someone@example.org"
	previous.Attachments = nil
	for _, initial := range []*Assessment{nil, {Reason: "Bearer confidential"}} {
		prompt := formatConversation(msg, []Message{previous, {AuthorID: "other-id", Content: "hi"}}, initial)
		for _, secret := range []string{"private-", "other-id", "alpha.beta", "someone@", "confidential"} {
			if strings.Contains(prompt, secret) {
				t.Errorf("sensitive prompt: %s", prompt)
			}
		}
		if !strings.Contains(prompt, "[attachments:") {
			t.Errorf("missing attachment line in prompt: %s", prompt)
		}
		if strings.Count(prompt, "speaker-1") != 2 || strings.Count(prompt, "speaker-2") != 1 {
			t.Fatalf("speaker continuity: %s", prompt)
		}
	}
}

func TestFormatConversationWindowPreservesOrderAndRedacts(t *testing.T) {
	around := ContextWindow{
		Before: []Message{
			{Source: "discord", RoomID: "private-room", MessageID: "msg-0", AuthorID: "secret-a", AuthorName: "SecretA", Content: "boss crashed again"},
		},
		RepliedTo: &Message{
			Source: "discord", RoomID: "private-room", MessageID: "msg-1", AuthorID: "secret-b", AuthorName: "SecretB", Content: "Authorization: Bearer tok.sec.val?",
		},
		After: []Message{
			{Source: "discord", RoomID: "private-room", MessageID: "msg-3", AuthorID: "secret-c", AuthorName: "SecretC", Content: "jajaja"},
		},
	}
	msg := Message{
		Source:           "discord",
		RoomID:           "private-room",
		RoomName:         "private-name",
		MessageID:        "msg-2",
		ReplyToMessageID: "msg-1",
		AuthorID:         "secret-a",
		AuthorName:       "SecretNick",
		Content:          "contact me@example.com",
		Attachments:      []string{"pic-alice@example.org.png"},
	}
	out := formatConversationWindow(msg, around, &Assessment{
		Severity: SeverityHigh, Category: "self_harm", SuggestedAction: SuggestNone, Reason: "Bearer confidential",
	})
	for _, secret := range []string{"secret-", "SecretA", "SecretB", "SecretC", "SecretNick", "private-room", "private-name", "tok.sec", "me@example", "alice@example", "confidential"} {
		if strings.Contains(out, secret) {
			t.Fatalf("sensitive value %q leaked in prompt:\n%s", secret, out)
		}
	}
	markers := []string{
		"Conversation context BEFORE the message under review (oldest to newest):",
		"Message being replied to:",
		"Message under review:",
		"Conversation context AFTER the message under review (oldest to newest):",
		"Initial screener flag:",
	}
	prevIdx := -1
	for _, marker := range markers {
		idx := strings.Index(out, marker)
		if idx <= prevIdx {
			t.Fatalf("marker %q out of order (%d <= %d):\n%s", marker, idx, prevIdx, out)
		}
		prevIdx = idx
	}
	if strings.Count(out, "speaker-1") != 2 || strings.Count(out, "speaker-2") != 1 || strings.Count(out, "speaker-3") != 1 {
		t.Fatalf("unexpected speaker continuity:\n%s", out)
	}
}

func TestFormatConversationWindowBotChannelContextAndPrivacy(t *testing.T) {
	ts := time.Date(2026, 12, 20, 0, 33, 38, 0, time.UTC)
	around := ContextWindow{
		Before: []Message{
			{Source: "discord", RoomID: "help-room-id", AuthorID: "spammer-secret", AuthorName: "SpammerNick", BotChannelKind: "help", TargetsBot: true, Content: "hi pakka", Timestamp: ts},
			{Source: "discord", RoomID: "help-room-id", AuthorID: "bot-secret-id", AuthorName: "PakkaBot", AuthorBot: true, Content: "Researching...", Timestamp: ts.Add(2 * time.Second)},
		},
	}
	msg := Message{
		Source:         "discord",
		RoomID:         "help-room-id",
		AuthorID:       "spammer-secret",
		AuthorName:     "SpammerNick",
		BotChannelKind: "help",
		TargetsBot:     true,
		Content:        "hi pakka again",
		Timestamp:      ts.Add(5 * time.Second),
	}
	out := formatConversationWindow(msg, around, nil)
	for _, secret := range []string{"spammer-secret", "SpammerNick", "bot-secret-id", "PakkaBot", "help-room-id"} {
		if strings.Contains(out, secret) {
			t.Fatalf("leaked %q in prompt:\n%s", secret, out)
		}
	}
	for _, want := range []string{
		"Channel context: Pakka auto-response support channel (#help).",
		"[00:33:38] [speaker-1 -> @Pakka]: hi pakka",
		"[00:33:40] [Pakka]: Researching...",
		"[00:33:43] [speaker-1 -> @Pakka]: hi pakka again",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in prompt:\n%s", want, out)
		}
	}
}
