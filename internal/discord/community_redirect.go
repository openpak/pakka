package discord

import (
	"sync"
	"time"
)

const communityHelp = "For help, open the **OpenPak Community app**. Try **Troubleshooting → Video guides** or **Help forum**. To open a private ticket, go to **Help → New request**. Download the app at <https://openpak.org/downloads>"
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
	if in.GuildID != "" {
		// Everyone in the channel can see the same reply.
		key[1] = ""
	}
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
