package discord

import (
	"pakka/internal/helpforum"
	"strings"
	"sync"
	"time"
)

const communityHelp = "Search **🎬・help-videos** by topic or error code and choose your language: " + helpforum.DiscordVideos + "\nFor private support, visit <https://openpak.org/help>."
const legacyHelp = communityHelp + "\nTo follow up on an existing Discord ticket, start your message with its number, for example `#123`."

type redirectLimiter struct {
	mu   sync.Mutex
	next map[[2]string]time.Time
}

func (l *redirectLimiter) allow(in Incoming) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.next == nil {
		l.next = make(map[[2]string]time.Time)
	}
	key := [2]string{in.ChannelID, in.AuthorID}
	if now.Before(l.next[key]) {
		return false
	}
	if len(l.next) >= 4096 {
		for k, t := range l.next {
			if !now.Before(t) {
				delete(l.next, k)
			}
		}
		if len(l.next) >= 4096 {
			return false
		}
	}
	l.next[key] = now.Add(10 * time.Minute)
	return true
}

// Older messages and indexed docs can still put retired directions in a reply.
func discordGuideReply(reply, slug string) string {
	lines := strings.Split(reply, "\n")
	kept := lines[:0]
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "openpak://") || strings.Contains(lower, "community app") || strings.Contains(lower, "openpak community app") || strings.Contains(lower, "openpak community** app") || strings.Contains(lower, "openpak.org/media/guides/") || strings.Contains(lower, "troubleshooting → video guides") {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) == len(lines) {
		return reply
	}
	result := strings.TrimSpace(strings.Join(kept, "\n"))
	url := helpforum.DiscordVideo(slug)
	if !strings.Contains(result, url) {
		result = strings.TrimSpace(result + "\n🎬 " + url)
	}
	return result
}
