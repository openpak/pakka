package discord

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	d "github.com/bwmarrin/discordgo"
)

type fakeGuide struct {
	guideAPI
	messages   []*d.Message
	sent       []*d.MessageSend
	failDelete bool
}

func (f *fakeGuide) ChannelMessagesPinned(string, ...d.RequestOption) ([]*d.Message, error) {
	return f.messages[len(f.messages)-1:], nil
}
func (f *fakeGuide) ChannelMessages(_ string, _ int, before, _, _ string, _ ...d.RequestOption) ([]*d.Message, error) {
	ms := f.messages
	if before != "" {
		ms = ms[100:]
	}
	return ms[:min(100, len(ms))], nil
}
func (f *fakeGuide) ChannelMessageUnpin(_, id string, _ ...d.RequestOption) error {
	m := f.messages[len(f.messages)-1]
	if m.ID != id {
		return errors.New("wrong pin")
	}
	m.Pinned = false
	return nil
}
func (f *fakeGuide) ChannelMessageSendComplex(_ string, msg *d.MessageSend, _ ...d.RequestOption) (*d.Message, error) {
	f.sent = append(f.sent, msg)
	m := &d.Message{ID: "500", Content: msg.Content, Author: &d.User{ID: "bot", Bot: true}, Timestamp: time.Now()}
	f.messages = append([]*d.Message{m}, f.messages...)
	return m, nil
}
func (f *fakeGuide) ChannelMessageDelete(_, id string, _ ...d.RequestOption) error {
	if f.failDelete || f.messages[len(f.messages)-1].ID != id {
		return errors.New("delete failed")
	}
	f.messages = f.messages[:len(f.messages)-1]
	return nil
}

func TestStickyGuide(t *testing.T) {
	for _, name := range []string{"help", "ayuda", "ajuda"} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			g := stickyGuide{"channel", "bot", guides[name], filepath.Join(t.TempDir(), "guide")}
			old := &d.Message{ID: "100", Author: &d.User{ID: "bot", Bot: true}, Content: g.text, Pinned: true, Timestamp: now.Add(-15 * time.Minute)}
			f := &fakeGuide{messages: []*d.Message{old}}
			check := func(want string) {
				t.Helper()
				got, err := g.check(context.Background(), f, now)
				if err != nil || got != want {
					t.Fatalf("%q %v, want %q", got, err, want)
				}
			}
			check("adopted")
			if old.Pinned {
				t.Fatal("still pinned")
			}
			for i := 1; i <= 10; i++ {
				f.messages = append([]*d.Message{{ID: strconv.Itoa(100 + i), Author: &d.User{Bot: i == 10}, Timestamp: now.Add(-time.Minute)}}, f.messages...)
			}
			check("idle")
			f.messages[0].Author.Bot = false
			f.messages[0].Timestamp = now.Add(-59 * time.Second)
			check("")
			f.messages[0].Timestamp = now.Add(-time.Minute)
			old.Timestamp = now.Add(-14 * time.Minute)
			check("")
			old.Timestamp = now.Add(-15 * time.Minute)
			for i := 111; i < 213; i++ {
				f.messages = append([]*d.Message{{ID: strconv.Itoa(i), Author: &d.User{}, Timestamp: now.Add(-time.Minute)}}, f.messages...)
			}
			f.failDelete = true
			if _, err := g.check(context.Background(), f, now); err == nil {
				t.Fatal("expected interrupted cleanup")
			}
			f.failDelete = false
			check("recovered")
			check("idle")
			if len(f.sent) != 1 || len(f.messages) != 113 {
				t.Fatal("duplicate guide or deleted player post")
			}
			msg := f.sent[0]
			if msg.Content != g.text || msg.Flags != d.MessageFlagsSuppressEmbeds|d.MessageFlagsSuppressNotifications || msg.AllowedMentions == nil || len(msg.AllowedMentions.Parse) != 0 {
				t.Fatal("unsafe payload")
			}
		})
	}
}

func TestStickyRejectsUnrelatedMessages(t *testing.T) {
	g := stickyGuide{"channel", "bot", guides["help"], filepath.Join(t.TempDir(), "guide")}
	m := &d.Message{ID: "100", Author: &d.User{ID: "someone"}, Content: g.text, Pinned: true}
	f := &fakeGuide{messages: []*d.Message{m}}
	reject := func() {
		t.Helper()
		if _, err := g.check(context.Background(), f, time.Now()); err == nil || !m.Pinned || len(f.sent) > 0 {
			t.Fatal("modified unrelated message")
		}
	}
	reject()
	m.Author.ID = "bot"
	m.Content = guides["ayuda"]
	reject()
	if err := g.save("100"); err != nil {
		t.Fatal(err)
	}
	reject()
}
