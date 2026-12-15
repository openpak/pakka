package discord

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"pakka/internal/tickets"
)

// fluxSupport projects only safe metadata into the authorized staff queue.
// Website responses (including error strings) can contain private text.
type fluxSupport struct {
	client *tickets.Client
	bridge *TicketBridge
}

func newFluxSupport(client *tickets.Client) *fluxSupport {
	if client == nil || client.BaseURL == "" || client.Key == "" {
		return nil
	}
	return &fluxSupport{client: client}
}

var errSupportQueue = errors.New("OpenPak ticket service unavailable")

func supportSummary(t tickets.Ticket) string {
	switch t.Category {
	case "account", "network", "wii-ds", "wiiu-3ds", "switch", "ps3", "ps4", "ps5", "xbox", "xbox360", "emulator", "saves", "app", "takedown":
	default:
		t.Category = "other"
	}
	return fmt.Sprintf("#%d · %s · %s", t.ID, t.Status, t.Category)
}

func (s *fluxSupport) List(ctx context.Context) (string, error) {
	if s == nil {
		return "", errSupportQueue
	}
	var out strings.Builder
	out.WriteString("**OpenPak support**")
	seen := map[int64]bool{}
	more := false
	for _, status := range []string{"open", "waiting"} {
		rows, err := s.client.List(ctx, status)
		if err != nil || rows == nil {
			return "", errSupportQueue
		}
		for _, t := range rows {
			if t.ID <= 0 || seen[t.ID] || t.Status != status {
				continue
			}
			seen[t.ID] = true
			line := "\n" + supportSummary(t)
			if out.Len()+len(line) > 1100 {
				more = true
				continue
			}
			out.WriteString(line)
		}
	}
	if len(seen) == 0 {
		out.WriteString("\nNo open or waiting support tickets.")
	} else if more {
		out.WriteString("\nMore in the OpenPak support dashboard.")
	}
	return out.String(), nil
}

func (s *fluxSupport) get(ctx context.Context, id string) (tickets.Ticket, error) {
	if s == nil {
		return tickets.Ticket{}, errSupportQueue
	}
	id = strings.TrimPrefix(id, "#")
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != id {
		return tickets.Ticket{}, errors.New("invalid OpenPak ticket ID")
	}
	r, err := s.client.Get(ctx, n)
	if errors.Is(err, tickets.ErrNotFound) {
		return tickets.Ticket{}, tickets.ErrNotFound
	}
	t := r.Ticket
	if err != nil || t.ID != n || (t.Status != "open" && t.Status != "waiting" && t.Status != "closed") {
		return tickets.Ticket{}, errSupportQueue
	}
	return t, nil
}

func (s *fluxSupport) CheckOpen(ctx context.Context, id string) (bool, error) {
	t, err := s.get(ctx, id)
	if errors.Is(err, tickets.ErrNotFound) {
		return false, nil
	}
	return err == nil && t.Status != "closed", err
}

func (s *fluxSupport) Action(ctx context.Context, action, id, body, actor string) (string, error) {
	action = strings.TrimPrefix(action, "!")
	body = strings.TrimSpace(body)
	actor = strings.TrimPrefix(actor, "fluxer:")
	if !snowID(actor) {
		return "", errors.New("invalid Fluxer staff ID")
	}
	actor = "fluxer:" + actor
	switch action {
	case "show", "claim":
		if body != "" {
			return "Use only the ticket ID.", nil
		}
	case "reply", "close":
		if action == "reply" && body == "" {
			return "Include a reply after the ticket ID.", nil
		}
		if len(body) > 20000 {
			return "Reply exceeds the ticket limit.", nil
		}
	default:
		return "", errors.New("unknown support command")
	}
	t, err := s.get(ctx, id)
	if errors.Is(err, tickets.ErrNotFound) {
		return "OpenPak ticket not found.", nil
	}
	if err != nil {
		return "", err
	}
	if action == "show" {
		return supportSummary(t), nil
	}
	if t.Status == "closed" {
		return fmt.Sprintf("Ticket #%d is closed.", t.ID), nil
	}
	if body != "" {
		discordOnly := strings.HasPrefix(t.AccountID, "discord:")
		dm := fmt.Sprintf("**Support reply on ticket #%d**\n%s", t.ID, body)
		if action == "close" {
			dm += "\n_This ticket is now closed._"
		}
		if discordOnly {
			if s.bridge == nil || s.bridge.discord == nil || !snowID(t.DiscordUserID) || t.AccountID != "discord:"+t.DiscordUserID {
				return "Discord delivery is unavailable. No reply was saved.", nil
			}
			if len([]rune(dm)) > 2000 {
				return "Shorten this reply for Discord. No reply was saved.", nil
			}
		}
		res, err := s.client.StaffReply(ctx, t.ID, actor, body, false, action == "close", nil)
		if err != nil || res.Ticket.ID != t.ID {
			return "Reply unconfirmed. Check OpenPak support before retrying.", nil
		}
		if discordOnly {
			if res.NotifyDiscord != t.DiscordUserID || res.Ticket.AccountID != t.AccountID || s.bridge.discord.SendDM(res.NotifyDiscord, dm, nil, nil) != nil {
				return fmt.Sprintf("Reply saved to ticket #%d. Discord delivery unconfirmed. Check manually before retrying.", t.ID), nil
			}
			if action == "close" {
				return fmt.Sprintf("Sent Discord reply and closed ticket #%d.", t.ID), nil
			}
			return fmt.Sprintf("Sent Discord reply for ticket #%d.", t.ID), nil
		}
		if action == "close" {
			return fmt.Sprintf("Reply saved and ticket #%d closed.", t.ID), nil
		}
		return fmt.Sprintf("Reply saved to ticket #%d.", t.ID), nil
	}
	if action == "claim" {
		if t.Assignee != "" && t.Assignee != actor {
			return fmt.Sprintf("Ticket #%d is already assigned.", t.ID), nil
		}
		res, err := s.client.Update(ctx, t.ID, actor, nil, &actor)
		if err != nil || res.Ticket.ID != t.ID || res.Ticket.Assignee != actor {
			return "", errSupportQueue
		}
		return fmt.Sprintf("Claimed ticket #%d.", t.ID), nil
	}
	status := "closed"
	res, err := s.client.Update(ctx, t.ID, actor, &status, nil)
	if err != nil || res.Ticket.ID != t.ID || res.Ticket.Status != status {
		return "", errSupportQueue
	}
	return fmt.Sprintf("Closed ticket #%d.", t.ID), nil
}
