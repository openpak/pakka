package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pakka/internal/tickets"
)

func supportFixture(t *testing.T, handler http.HandlerFunc) *fluxSupport {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return newFluxSupport(tickets.NewClient(ts.URL, "fixture"))
}

func TestFluxSupportList(t *testing.T) {
	s := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/tickets" || r.Method != "GET" {
			t.Error("wrong endpoint")
		}
		switch r.URL.Query().Get("status") {
		case "open":
			fmt.Fprint(w, `{"tickets":[{"id":10,"subject":"PRIVATE","category":"switch","account_id":"PRIVATE","status":"open"},{"id":11,"category":"PRIVATE","status":"closed"}]}`)
		case "waiting":
			fmt.Fprint(w, `{"tickets":[{"id":12,"assignee":"PRIVATE","category":"PRIVATE","status":"waiting"}]}`)
		default:
			t.Error("missing status")
		}
	})
	got, err := s.List(context.Background())
	if err != nil || !strings.Contains(got, "#10 · open · switch") || !strings.Contains(got, "#12 · waiting · other") || strings.Contains(got, "PRIVATE") || strings.Contains(got, "#11") {
		t.Fatal(got, err)
	}
}

func TestFluxSupportBounded(t *testing.T) {
	s := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
		rows := []tickets.Ticket{}
		for i := 1; i <= 50; i++ {
			rows = append(rows, tickets.Ticket{ID: int64(i), Status: "open", Category: "network"})
		}
		json.NewEncoder(w).Encode(map[string]any{"tickets": rows})
	})
	got, err := s.List(context.Background())
	if err != nil || len(got) > 1150 || !strings.Contains(got, "dashboard") {
		t.Fatal(got, err)
	}
}

func TestFluxSupportActions(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"show", "claim", "reply", "close", "final", "discord", "dmfail", "uncertain", "closed"} {
		t.Run(action, func(t *testing.T) {
			replies := make(chan bool, 2)
			ticket := tickets.Ticket{ID: 10, Status: "waiting", Category: "app", AccountID: "player", Subject: "PRIVATE"}
			if action == "discord" || action == "dmfail" {
				ticket.AccountID = "discord:12"
				ticket.DiscordUserID = "12"
			}
			if action == "closed" {
				ticket.Status = "closed"
			}
			s := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
				current := ticket
				if r.Method == "GET" && r.URL.Path == "/internal/tickets/10" {
					json.NewEncoder(w).Encode(tickets.TicketResult{Ticket: current, Messages: []*tickets.Message{{Body: "PRIVATE"}}})
					return
				}
				replies <- true
				var req struct {
					Actor, Message   string
					Internal, Close  bool
					Status, Assignee *string
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Actor != "fluxer:99" {
					t.Error("wrong attribution")
				}
				if action == "claim" || action == "close" {
					if r.Method != "PATCH" || r.URL.Path != "/internal/tickets/10" {
						t.Error("wrong patch")
					}
					if action == "claim" {
						if req.Assignee == nil || *req.Assignee != req.Actor || req.Status != nil {
							t.Error("bad claim")
						}
						current.Assignee = req.Actor
					} else {
						if req.Assignee != nil || req.Status == nil || *req.Status != "closed" {
							t.Error("bad close")
						}
						current.Status = "closed"
					}
				} else {
					if r.Method != "POST" || r.URL.Path != "/internal/tickets/10/staff-reply" || req.Message != "PRIVATE" || req.Internal || req.Close != (action == "final") {
						t.Error("bad reply")
					}
					if action == "uncertain" {
						http.Error(w, `{"error":"PRIVATE"}`, 500)
						return
					}
					if req.Close {
						current.Status = "closed"
					}
				}
				json.NewEncoder(w).Encode(tickets.ReplyResult{Ticket: current, NotifyDiscord: current.DiscordUserID})
			})
			d := newFakeTicketDiscord()
			if action == "dmfail" {
				d.dmErr = errors.New("PRIVATE")
			}
			s.bridge = &TicketBridge{discord: d}
			if ok, err := s.CheckOpen(ctx, "#10"); err != nil || ok == (action == "closed") {
				t.Fatal(ok, err)
			}
			cmd, body := action, ""
			switch action {
			case "final":
				cmd, body = "!close", "PRIVATE"
			case "closed", "reply", "discord", "dmfail", "uncertain":
				cmd, body = "!reply", "PRIVATE"
			}
			got, err := s.Action(ctx, cmd, "#10", body, "99")
			if err != nil || got == "" || strings.Contains(got, "PRIVATE") {
				t.Fatal(got, err)
			}
			if (action == "dmfail" || action == "uncertain") != strings.Contains(got, "unconfirmed") {
				t.Fatal(got)
			}
			if (action == "show" || action == "closed") != (len(replies) == 0) || len(replies) > 1 {
				t.Fatal("unexpected writes")
			}
			if (action == "discord") != (len(d.dms["12"]) == 1) {
				t.Fatal("DM routing")
			}
		})
	}
}

func TestFluxSupportErrors(t *testing.T) {
	s := supportFixture(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"PRIVATE"}`, 500)
	})
	if got, err := s.List(context.Background()); err == nil || got != "" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(got, err)
	}
	if got, err := s.Action(context.Background(), "show", "1", "", "fluxer:99"); err == nil || got != "" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(got, err)
	}
	if newFluxSupport(nil) != nil {
		t.Fatal("missing client")
	}
}
