// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestFluxerGatewayReadiness(t *testing.T) {
	for _, ready := range []bool{false, true} {
		t.Run(map[bool]string{true: "ready", false: "heartbeatOnly"}[ready], func(t *testing.T) {
			peer := make(chan *websocket.Conn, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := websocket.Upgrader{}
				conn, err := u.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				peer <- conn
			}))
			defer server.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			remote := <-peer
			defer remote.Close()
			remote.SetReadDeadline(time.Now().Add(5 * time.Second))
			send := func(msg string) {
				t.Helper()
				if err := remote.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			wake := make(chan struct{}, 4)
			desk := fluxDesk{token: "synthetic", parent: "40"}
			go func() {
				defer close(done)
				desk.gatewaySession(ctx, client, wake, slog.New(slog.NewTextHandler(io.Discard, nil)), 1500*time.Millisecond)
			}()
			send(`{"op":10,"d":{"heartbeat_interval":1000}}`)
			read := func(want int) {
				t.Helper()
				var msg struct{ Op int }
				if err := remote.ReadJSON(&msg); err != nil {
					t.Fatal(err)
				}
				if msg.Op != want {
					t.Fatalf("expected opcode %d, received %d", want, msg.Op)
				}
			}
			read(2)
			const event = `{"op":0,"t":"MESSAGE_CREATE","d":{"channel_id":"40"}}`
			send(event)
			if ready {
				send(`{"op":0,"t":"READY"}`)
				send(`{"op":0,"t":"READY"}`)
				send(event)
			}
			read(1)
			send(`{"op":11}`)
			if ready {
				read(1)
				if len(wake) != 2 {
					t.Fatalf("expected READY and one message, got %d wakes", len(wake))
				}
				cancel()
			}
			select {
			case <-done:
			case <-time.After(1200 * time.Millisecond):
				t.Fatal("session did not close on cancellation or readiness timeout")
			}
			if !ready && len(wake) != 0 {
				t.Fatal("unidentified session woke poller")
			}
		})
	}
}
