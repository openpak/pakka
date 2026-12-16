package moderation

import (
	"strings"
	"testing"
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
