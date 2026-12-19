package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"pakka/internal/liveevents"
	"pakka/internal/publisher"
)

// LiveEventsAdmin abstracts *liveevents.Service so tests can inject doubles.
type LiveEventsAdmin interface {
	Snapshot(ctx context.Context, kind string) (liveevents.Snapshot, error)
	DryRun(ctx context.Context, plan publisher.EventPlan) (liveevents.DryRunResult, error)
	Cancel(ctx context.Context, actor, kind, id string) error
	PreviewRewardGrant(ctx context.Context, plan publisher.EventRewardPlan) (liveevents.RewardGrantPreview, error)
	PollOnce(ctx context.Context, now time.Time) (liveevents.PollSummary, error)
}

// SetLiveEvents attaches live-event status and orchestration commands.
func (b *Bot) SetLiveEvents(le LiveEventsAdmin) { b.events = le }

const eventsUsage = "usage: `events [status] [kind]` · staff: `events dry-run|propose <kind> <json>`, `events reward preview|propose <kind> <event_id> <item_id> [min_matches] [reason...]`, `events approve|reject <draft_id>`, `events poll`, `events cancel <kind> <id>`"

func (b *Bot) cmdEvents(ctx context.Context, in Incoming, args []string) string {
	if b.events == nil {
		return "live events monitoring is disabled"
	}
	sub := "status"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	if liveevents.IsValidKind(sub) {
		return formatLiveEventsStatus(ctx, b.events, sub, b.isStaff(in))
	}
	if sub == "status" {
		kind := ""
		if len(rest) > 0 {
			kind = strings.ToLower(strings.TrimSpace(rest[0]))
		}
		return formatLiveEventsStatus(ctx, b.events, kind, b.isStaff(in))
	}

	if !b.isStaff(in) {
		return "event orchestration commands are for staff only (status is available to everyone)"
	}

	switch sub {
	case "dry-run", "propose":
		if len(rest) < 2 {
			return fmt.Sprintf("usage: `events %s <kind> <json>`", sub)
		}
		plan := publisher.EventPlan{
			Kind:    strings.ToLower(strings.TrimSpace(rest[0])),
			Payload: json.RawMessage(strings.Join(rest[1:], " ")),
		}
		if err := plan.Validate(); err != nil {
			return err.Error()
		}
		dry, err := b.events.DryRun(ctx, plan)
		if err != nil {
			return "dry-run failed: " + err.Error()
		}
		if sub == "dry-run" {
			return fmt.Sprintf("dry-run OK (`%s`): %s", dry.Kind, dry.Summary)
		}
		if b.publisher == nil {
			return "publishing is not configured"
		}
		a := publisher.Action{
			Tool:      publisher.ToolEventPublish,
			Category:  publisher.EventKindCategory(plan.Kind),
			EventID:   "event:publish:" + plan.Kind + ":" + strings.TrimSpace(dry.ID),
			LiveEvent: &plan,
		}
		out, err := b.publisher.Submit(ctx, publisher.Staff("discord:"+in.AuthorID), a, false)
		if err != nil {
			return "failed to queue event draft: " + err.Error()
		}
		return fmt.Sprintf("dry-run OK; queued draft `%s` (%s)\nApprove with `%s events approve %s`",
			out.DraftID, dry.Summary, b.prefix, out.DraftID)

	case "approve":
		if b.publisher == nil {
			return "publishing is not configured"
		}
		if len(rest) < 1 {
			return "usage: `events approve <draft_id>`"
		}
		d, ok := b.publisher.Queue().Get(rest[0])
		if !ok {
			return "no such draft"
		}
		if d.Action.Tool != publisher.ToolEventPublish && d.Action.Tool != publisher.ToolEventReward {
			return fmt.Sprintf("draft `%s` is %s, not a live-event draft (use `%s publish approve %s`)", d.ID, d.Action.Tool, b.prefix, d.ID)
		}
		res, err := b.publisher.Approve(ctx, publisher.Staff("discord:"+in.AuthorID), d.ID)
		if err != nil {
			return "not published: " + err.Error()
		}
		if d.Action.Tool == publisher.ToolEventReward && res.Result != nil {
			return fmt.Sprintf("granted live-event reward draft `%s` (%s %s: item=%s granted=%s already_owned=%s unknown=%s)",
				res.ID, res.Result.Refs["kind"], res.Result.Refs["event_id"], res.Result.Refs["item"],
				res.Result.Refs["granted"], res.Result.Refs["already_owned"], res.Result.Refs["unknown"])
		}
		out := fmt.Sprintf("published live-event draft `%s`", res.ID)
		if res.Result != nil && res.Result.Refs["kind"] != "" {
			out += fmt.Sprintf(" (%s %s)", res.Result.Refs["kind"], res.Result.Refs["event_id"])
		}
		return out

	case "reject":
		if b.publisher == nil {
			return "publishing is not configured"
		}
		if len(rest) < 1 {
			return "usage: `events reject <draft_id> [reason]`"
		}
		d, ok := b.publisher.Queue().Get(rest[0])
		if !ok {
			return "no such draft"
		}
		if d.Action.Tool != publisher.ToolEventPublish && d.Action.Tool != publisher.ToolEventReward {
			return fmt.Sprintf("draft `%s` is %s, not a live-event draft", d.ID, d.Action.Tool)
		}
		reason := strings.TrimSpace(strings.Join(rest[1:], " "))
		if _, err := b.publisher.RejectWithReason(publisher.Staff("discord:"+in.AuthorID), d.ID, reason); err != nil {
			return "not rejected: " + err.Error()
		}
		return "rejected live-event draft `" + d.ID + "`"

	case "reward":
		if len(rest) < 4 {
			return "usage: `events reward preview|propose <kind> <event_id> <item_id> [min_matches] [reason...]`"
		}
		action := strings.ToLower(rest[0])
		if action != "preview" && action != "propose" {
			return "usage: `events reward preview|propose <kind> <event_id> <item_id> [min_matches] [reason...]`"
		}
		minMatches := 1
		reasonStart := 4
		if len(rest) > 4 {
			if n, err := strconv.Atoi(rest[4]); err == nil {
				minMatches = n
				reasonStart = 5
			}
		}
		reason := strings.TrimSpace(strings.Join(rest[reasonStart:], " "))
		if reason == "" {
			reason = fmt.Sprintf("%s %s reward", rest[1], rest[2])
		}
		plan := publisher.EventRewardPlan{
			Kind:       rest[1],
			EventID:    rest[2],
			ItemID:     rest[3],
			MinMatches: minMatches,
			Reason:     reason,
		}
		prev, err := b.events.PreviewRewardGrant(ctx, plan)
		if err != nil {
			return "reward preview failed: " + err.Error()
		}
		if action == "preview" {
			return fmt.Sprintf("reward preview (`%s` #%s -> `%s`): %d eligible (%d participants, %d unlinked, min %d match(es))",
				prev.Kind, prev.EventID, prev.ItemID, prev.EligibleCount, prev.TotalParticipants, prev.UnlinkedCount, prev.MinMatches)
		}
		if b.publisher == nil {
			return "publishing is not configured"
		}
		a := publisher.Action{
			Tool:            publisher.ToolEventReward,
			Category:        publisher.EventKindCategory(prev.Plan.Kind),
			EventID:         "event:reward:" + prev.Plan.Kind + ":" + prev.Plan.EventID + ":" + prev.Plan.ItemID,
			LiveEventReward: &prev.Plan,
		}
		out, err := b.publisher.Submit(ctx, publisher.Staff("discord:"+in.AuthorID), a, false)
		if err != nil {
			return "failed to queue event reward draft: " + err.Error()
		}
		return fmt.Sprintf("reward preview OK (%d eligible); queued draft `%s`\nApprove with `%s events approve %s`",
			prev.EligibleCount, out.DraftID, b.prefix, out.DraftID)

	case "poll":
		sum, err := b.events.PollOnce(ctx, time.Time{})
		if err != nil {
			return "poll failed: " + err.Error()
		}
		if sum.Baselined {
			return "live-events watcher baselined silently"
		}
		msg := fmt.Sprintf("live-events poll complete: %d posted", sum.Posted)
		if len(sum.Errors) > 0 {
			msg += "; errors: " + strings.Join(sum.Errors, "; ")
		}
		return msg

	case "cancel":
		if len(rest) < 2 {
			return "usage: `events cancel <kind> <id>`"
		}
		if err := b.events.Cancel(ctx, "staff:discord:"+in.AuthorID, rest[0], rest[1]); err != nil {
			return "cancel failed: " + err.Error()
		}
		return fmt.Sprintf("cancelled %s event `%s`", rest[0], rest[1])
	}

	return fmt.Sprintf("unknown events command %q — %s", sub, eventsUsage)
}

func formatLiveEventsStatus(ctx context.Context, le LiveEventsAdmin, kind string, staff bool) string {
	snap, err := le.Snapshot(ctx, kind)
	if err != nil {
		if staff {
			return err.Error()
		}
		return "Live events status is temporarily unavailable."
	}
	order := liveevents.AllKinds()
	if kind != "" && !strings.EqualFold(kind, "all") {
		order = []string{kind}
	}
	var sb strings.Builder
	for _, k := range order {
		ks, ok := snap.Kinds[k]
		if !ok {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		if staff {
			fmt.Fprintf(&sb, "**%s** (`%s`)", ks.Label, ks.Kind)
		} else {
			fmt.Fprintf(&sb, "**%s**", ks.Label)
		}
		switch {
		case !ks.Configured:
			if staff {
				sb.WriteString(" — not configured")
			} else {
				sb.WriteString(" — no active or scheduled events")
			}
		case !ks.Reachable:
			if staff {
				fmt.Fprintf(&sb, " — unreachable (%s)", ks.Error)
			} else {
				sb.WriteString(" — temporarily unavailable")
			}
		case ks.Current == nil && len(ks.Upcoming) == 0:
			sb.WriteString(" — no active or scheduled events")
		default:
			if ks.Current != nil {
				if staff {
					fmt.Fprintf(&sb, " — %s (`%s`, phase **%s**", ks.Current.Title, ks.Current.ID, ks.Current.Phase)
				} else {
					title := playerEventTitle(ks.Label, ks.Current.Title, ks.Current.ID)
					fmt.Fprintf(&sb, " — %s (phase **%s**", title, ks.Current.Phase)
				}
				if ks.Current.Participants > 0 {
					fmt.Fprintf(&sb, ", %d players", ks.Current.Participants)
				}
				if ks.Current.Leader != "" {
					fmt.Fprintf(&sb, ", leading: **%s**", ks.Current.Leader)
				}
				sb.WriteString(")")
			} else if len(ks.Upcoming) > 0 {
				u := ks.Upcoming[0]
				if staff {
					fmt.Fprintf(&sb, " — upcoming: %s (`%s`", u.Title, u.ID)
					if u.Start != nil {
						fmt.Fprintf(&sb, ", starts %s", u.Start.UTC().Format("Jan 2 15:04 UTC"))
					}
					sb.WriteString(")")
				} else {
					title := playerEventTitle(ks.Label, u.Title, u.ID)
					fmt.Fprintf(&sb, " — upcoming: %s", title)
					if u.Start != nil {
						fmt.Fprintf(&sb, " (starts %s)", u.Start.UTC().Format("Jan 2 15:04 UTC"))
					}
				}
			}
		}
	}
	if sb.Len() == 0 {
		return "no event kinds available"
	}
	return sb.String()
}

func playerEventTitle(fallbackLabel, title, id string) string {
	t := strings.TrimSpace(title)
	if t == "" || (id != "" && strings.EqualFold(t, strings.TrimSpace(id))) || strings.HasPrefix(t, "#") {
		return fallbackLabel
	}
	return t
}
