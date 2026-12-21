package discord

import (
	"regexp"
	"time"
)

var capacitySignal = regexp.MustCompile(`^capacity (ok|warning|rapid-loss|critical) root free=[0-9.]+GiB available=[0-9.]+%$`)
var hostLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,62}$`)

type Stream struct {
	LastSeen *time.Time `json:"last_seen"`
	State    string     `json:"state"`
}

func (w *LogWatcher) ExpectHosts(hosts []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = time.Now()
	w.hosts = make(map[string]time.Time)
	for _, h := range hosts {
		if hostLabel.MatchString(h) {
			w.hosts[h] = time.Time{}
		}
	}
}
func (w *LogWatcher) Streams(now time.Time) map[string]Stream {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]Stream{}
	for h, t := range w.hosts {
		s := Stream{State: "fresh"}
		if t.IsZero() {
			s.State = "waiting"
			t = w.started
		} else {
			v := t.UTC()
			s.LastSeen = &v
		}
		if now.Sub(t) > 16*time.Minute {
			s.State = "stale"
		}
		out[h] = s
	}
	return out
}
