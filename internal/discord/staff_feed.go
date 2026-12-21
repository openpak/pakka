package discord

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"pakka/internal/config"
	"pakka/internal/privacy"
	"pakka/internal/store"
)

type StaffEvent struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Stream  string    `json:"stream"`
	Message string    `json:"message"`
}

// StaffFeed treats legacy staff IDs as routing keys only. A storage error
// must never cause a retry over Discord.
type StaffFeed struct {
	routes map[string]string
	mu     sync.Mutex
	doc    store.Doc
	events []StaffEvent
}

func NewStaffFeed(st *store.Store, c config.Config) (*StaffFeed, error) {
	f := &StaffFeed{doc: st.Doc("community-staff"), routes: map[string]string{}}
	f.routes[c.LogModChannel] = "logs"
	f.routes[c.LogOpsChannel] = "logs"
	f.routes[c.AlertsChannel] = "alerts"
	f.routes[c.ModReviewChannel] = "moderation"
	delete(f.routes, "")
	err := f.doc.Load(&f.events)
	return f, err
}

func (f *StaffFeed) handles(channel string) bool { return f != nil && f.routes[channel] != "" }

func (f *StaffFeed) Events() []StaffEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

func (f *StaffFeed) post(stream, id, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	if id == "" {
		id = fmt.Sprintf("community-%d", now.UnixNano())
	}
	msg := []rune(privacy.Sanitize(text))
	next := []StaffEvent{{id, now, stream, string(msg[:min(len(msg), 1200)])}}
	counts := map[string]int{stream: 1}
	for _, e := range f.events {
		if e.Stream == stream && e.ID == id || counts[e.Stream] >= 100 {
			continue
		}
		next = append(next, e)
		counts[e.Stream]++
	}
	if err := f.doc.Save(next); err != nil {
		return "", err
	}
	f.events = next
	return id, nil
}

type staffSender struct {
	Sender
	feed *StaffFeed
}

func (s staffSender) ChannelMessageSend(channel, text string, opts ...discordgo.RequestOption) (*discordgo.Message, error) {
	if !s.feed.handles(channel) {
		return s.Sender.ChannelMessageSend(channel, text, opts...)
	}
	id, err := s.feed.post(s.feed.routes[channel], "", text)
	if err != nil {
		return nil, err
	}
	return &discordgo.Message{ChannelID: channel, ID: id}, nil
}

func (b *Bot) SetStaffFeed(f *StaffFeed) { b.staffFeed = f }
