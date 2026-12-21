package tickets

import (
	"strings"
	"testing"
)

func opening(body string) Event {
	return Event{Type: "opened", Source: "web", Ticket: Ticket{ID: 1, Subject: "Help", Status: "open", Category: "switch", Messages: 1}, Message: &Message{ID: 5, TicketID: 1, Body: body}}
}

func TestOpeningAnswers(t *testing.T) {
	for body, want := range map[string]string{
		"Game needs update":                                  "15-updating-games-eshop",
		"Hello Pakka, how do I update my game?":              "15-updating-games-eshop",
		"Mario Kart 8 Deluxe needs an update":                "15-updating-games-eshop",
		"A software update is required.":                     "15-updating-games-eshop",
		"Error code 2124-3001":                               "15-updating-games-eshop",
		"How do I install OpenPak Switch Patcher?":           "01-install-switch-patcher",
		"Can I play with friends on Nintendo Switch Online?": "No.",
		"What does Requestable mean?":                        "no OpenPak server",
		"2618-0201":                                          "08-fix-nat-type-f",
	} {
		ev := opening(body)
		a := ticketAnswer(ev)
		ev.Source = "app"
		if !strings.Contains(a, want) || !strings.Contains(a, "reply here") || ticketAnswer(ev) != a {
			t.Errorf("%q => %q", body, a)
		}
	}
}

func TestManualReview(t *testing.T) {
	for _, body := range []string{"it doesn't work", "I updated but 2124-3001 still appears", "Game needs update and I lost my saves", "2124-3001 2321-4992", "I already watched the video", "Can you add the latest update to the shop?", "I need staff", "My account was hacked"} {
		if ticketAnswer(opening(body)) != "" {
			t.Error(body)
		}
	}
	for _, change := range []func(*Event){
		func(e *Event) { e.Source = "discord" }, func(e *Event) { e.Type = "player_reply" },
		func(e *Event) { e.Ticket.Subject = "[Bug] Game update" }, func(e *Event) { e.Ticket.Subject = "Lost save data" },
		func(e *Event) { e.Ticket.Category = "account" }, func(e *Event) { e.Ticket.Category = "takedown" },
		func(e *Event) { e.Ticket.Messages = 2 }, func(e *Event) { e.Ticket.Status = "closed" },
		func(e *Event) { e.Ticket.Assignee = "staff" }, func(e *Event) { e.Message.AttachmentSize = 1 },
		func(e *Event) { e.Message.Internal = true }, func(e *Event) { e.Ticket.DiscordThreadID = "bound" },
	} {
		e := opening("2124-3001")
		change(&e)
		if ticketAnswer(e) != "" {
			t.Fatal(e)
		}
	}
}

func TestDraftSuggestion(t *testing.T) {
	c := &Client{}
	a, g := c.Suggest("Help", "switch", "Game needs update")
	if g != "15-updating-games-eshop" || strings.Contains(a, "closed") {
		t.Fatalf("%s %s", a, g)
	}
	c.Check = func(string, string, string) string { return "incident" }
	if a, g = c.Suggest("Help", "switch", "Game needs update"); a != "incident" || g != "review" {
		t.Fatal(a, g)
	}
	if a, _ = c.Suggest("Help", "account", "Game needs update"); a != "" {
		t.Fatal(a)
	}
}
