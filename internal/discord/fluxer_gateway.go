// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/gorilla/websocket"
)

// The gateway advertises real availability and wakes the durable poller.
// Never run commands from unverified event bodies.
func (d *fluxDesk) gateway(ctx context.Context, wake chan<- struct{}, log *slog.Logger) {
	delay := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		d.session(ctx, wake, log)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		log.Warn("Fluxer gateway disconnected", "retry", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, time.Minute)
	}
}
func (d *fluxDesk) session(ctx context.Context, wake chan<- struct{}, log *slog.Logger) {
	c, resp, err := websocket.DefaultDialer.DialContext(ctx, "wss://community.openpak.org/gateway?v=1&encoding=json", nil)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return
	}
	d.gatewaySession(ctx, c, wake, log, 30*time.Second)
}

func (d *fluxDesk) gatewaySession(ctx context.Context, c *websocket.Conn, wake chan<- struct{}, log *slog.Logger, readyTimeout time.Duration) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	c.SetReadLimit(16 << 20)
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	var hello struct {
		Op int
		D  struct {
			Interval int `json:"heartbeat_interval"`
		}
	}
	if c.ReadJSON(&hello) != nil || hello.Op != 10 || hello.D.Interval < 1000 || hello.D.Interval > 120000 {
		return
	}
	interval := time.Duration(hello.D.Interval) * time.Millisecond
	write := func(op int, data any) error {
		c.SetWriteDeadline(time.Now().Add(8 * time.Second))
		return c.WriteJSON(map[string]any{"op": op, "d": data})
	}
	if write(2, map[string]any{"token": "Bot " + d.token, "presence": map[string]any{"status": "online", "afk": false}, "properties": map[string]string{"os": "linux", "browser": "Pakka", "device": "Pakka"}}) != nil {
		return
	}
	type event struct {
		Op int
		S  *int64
		T  string
		D  json.RawMessage
	}
	events := make(chan event, 16)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(events)
		for {
			var e event
			c.SetReadDeadline(time.Now().Add(3 * interval))
			if c.ReadJSON(&e) != nil {
				return
			}
			select {
			case events <- e:
			case <-done:
				return
			}
		}
	}()
	// A responsive transport can acknowledge heartbeats without completing
	// identification. Bound that wait independently of the read deadline.
	readyTimer := time.NewTimer(readyTimeout)
	defer readyTimer.Stop()
	waiting := readyTimer.C
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var seq *int64
	awaiting := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-waiting:
			log.Warn("Fluxer gateway timed out waiting for READY")
			return
		case <-ticker.C:
			if awaiting || write(1, seq) != nil {
				return
			}
			awaiting = true
		case e, ok := <-events:
			if !ok {
				return
			}
			if e.S != nil {
				seq = e.S
			}
			switch e.Op {
			case 1:
				if write(1, seq) != nil {
					return
				}
			case 7, 9:
				return
			case 11:
				awaiting = false
			case 0:
				switch e.T {
				case "READY":
					if waiting == nil {
						continue
					}
					readyTimer.Stop()
					waiting = nil
					log.Info("Fluxer gateway ready")
				case "MESSAGE_CREATE", "THREAD_CREATE":
					if waiting != nil || wake == nil {
						continue
					}
					var meta struct {
						Channel string `json:"channel_id"`
						Parent  string `json:"parent_id"`
						Author  struct{ Bot bool }
					}
					if json.Unmarshal(e.D, &meta) != nil || meta.Author.Bot || !(meta.Parent == d.parent || meta.Channel == d.staff || meta.Channel == d.parent) {
						continue
					}
				default:
					continue
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
	}
}
