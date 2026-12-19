package discord

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"pakka/internal/publisher"
	"pakka/internal/splatfest"
)

// SplatfestAdmin is the Discord adapter's interface to internal/splatfest.
type SplatfestAdmin interface {
	Snapshot(ctx context.Context, game string) (splatfest.Snapshot, error)
	DryRun(ctx context.Context, plan publisher.SplatfestPlan) (splatfest.DryRunResult, error)
	PreviewRewardGrant(ctx context.Context, plan publisher.SplatfestRewardPlan) (splatfest.RewardGrantPreview, error)
	PollOnce(ctx context.Context, now time.Time) (splatfest.PollSummary, error)
	CancelS3(ctx context.Context, actor, id string) error
}

// SetSplatfest attaches Splatfest status and orchestration commands.
func (b *Bot) SetSplatfest(sf SplatfestAdmin) { b.splatfest = sf }

const splatfestUsage = "`splatfest [status] [s1|s2|s3]` status; staff: " +
	"`splatfest results [s1|s2|s3] [id]`, " +
	"`splatfest dry-run|propose s1 <id> <teamA> <teamB> <stages_csv> <announce> <start> <end> <result>`, " +
	"`splatfest dry-run|propose s2 <id> <teamA> <teamB> <announce> <start> <end> <result>`, " +
	"`splatfest dry-run|propose s3 <id> <game_data> <rev> <teams_csv> <open> <start> <mid> <end> <close> [regions_csv]`, " +
	"`splatfest reward preview|propose <s1|s2|s3> <fest_id> <item_id> [min_matches] [reason...]`, " +
	"`splatfest approve <draft_id>`, `splatfest reject <draft_id> [reason]`, `splatfest poll`, `splatfest cancel s3 <id>`"

func (b *Bot) cmdSplatfest(ctx context.Context, in Incoming, args []string) string {
	if b.splatfest == nil {
		return "splatfest management is not configured"
	}
	if quoted := splitSplatfestQuotedArgs(in.Content); len(quoted) > 0 {
		args = quoted
	}
	sub := ""
	if len(args) > 0 {
		sub = strings.ToLower(args[0])
	}
	switch sub {
	case "", "status":
		game := ""
		if len(args) > 1 {
			game = strings.ToLower(args[1])
		}
		return formatSplatfestStatus(ctx, b.splatfest, game, b.isStaff(in))
	case "s1", "s2", "s3":
		return formatSplatfestStatus(ctx, b.splatfest, sub, b.isStaff(in))
	}

	if !b.isStaff(in) {
		return "splatfest commands other than status are for staff only"
	}

	rest := args[1:]
	switch sub {
	case "results":
		var game, id string
		for _, a := range rest {
			low := strings.ToLower(a)
			if game == "" && (low == "s1" || low == "s2" || low == "s3") {
				game = low
				continue
			}
			if id == "" {
				id = a
			}
		}
		return formatSplatfestResults(ctx, b.splatfest, game, id)

	case "dry-run", "propose":
		plan, err := parseSplatfestPlanArgs(rest)
		if err != nil {
			return err.Error()
		}
		dry, err := b.splatfest.DryRun(ctx, plan)
		if err != nil {
			return "dry-run failed: " + err.Error()
		}
		if sub == "dry-run" {
			return fmt.Sprintf("dry-run OK (`%s` #%s): %s", dry.Game, dry.ID, dry.Message)
		}
		if b.publisher == nil {
			return "publishing is not configured"
		}
		a := publisher.Action{
			Tool:      publisher.ToolSplatfest,
			Category:  publisher.CatSplatfest,
			EventID:   "splatfest:publish:" + dry.Plan.Game + ":" + dry.Plan.ID,
			Splatfest: &dry.Plan,
		}
		out, err := b.publisher.Submit(ctx, publisher.Staff("discord:"+in.AuthorID), a, false)
		if err != nil {
			return "failed to queue Splatfest draft: " + err.Error()
		}
		return fmt.Sprintf("dry-run OK; queued draft `%s` (%s)\nApprove with `%s splatfest approve %s`",
			out.DraftID, dry.Message, b.prefix, out.DraftID)

	case "approve":
		if b.publisher == nil {
			return "publishing is not configured"
		}
		if len(rest) < 1 {
			return "usage: `splatfest approve <draft_id>`"
		}
		d, ok := b.publisher.Queue().Get(rest[0])
		if !ok {
			return "no such draft"
		}
		if d.Action.Tool != publisher.ToolSplatfest && d.Action.Tool != publisher.ToolSplatfestReward {
			return fmt.Sprintf("draft `%s` is %s, not a Splatfest draft (use `%s publish approve %s`)", d.ID, d.Action.Tool, b.prefix, d.ID)
		}
		res, err := b.publisher.Approve(ctx, publisher.Staff("discord:"+in.AuthorID), d.ID)
		if err != nil {
			return "not published: " + err.Error()
		}
		if d.Action.Tool == publisher.ToolSplatfestReward {
			out := fmt.Sprintf("granted Splatfest rewards draft `%s`", res.ID)
			if res.Result != nil && res.Result.Refs["item"] != "" {
				out += fmt.Sprintf(" (%s %s: item=%s granted=%s already_owned=%s unknown=%s)",
					res.Result.Refs["game"], res.Result.Refs["fest"], res.Result.Refs["item"],
					res.Result.Refs["granted"], res.Result.Refs["already_owned"], res.Result.Refs["unknown"])
			}
			return out
		}
		out := fmt.Sprintf("published Splatfest draft `%s`", res.ID)
		if res.Result != nil && res.Result.Refs["fest"] != "" {
			out += fmt.Sprintf(" (%s %s)", res.Result.Refs["game"], res.Result.Refs["fest"])
		}
		return out

	case "reject":
		if b.publisher == nil {
			return "publishing is not configured"
		}
		if len(rest) < 1 {
			return "usage: `splatfest reject <draft_id> [reason]`"
		}
		d, ok := b.publisher.Queue().Get(rest[0])
		if !ok {
			return "no such draft"
		}
		if d.Action.Tool != publisher.ToolSplatfest && d.Action.Tool != publisher.ToolSplatfestReward {
			return fmt.Sprintf("draft `%s` is %s, not a Splatfest draft", d.ID, d.Action.Tool)
		}
		reason := strings.TrimSpace(strings.Join(rest[1:], " "))
		if _, err := b.publisher.RejectWithReason(publisher.Staff("discord:"+in.AuthorID), d.ID, reason); err != nil {
			return "not rejected: " + err.Error()
		}
		return "rejected Splatfest draft `" + d.ID + "`"

	case "reward":
		if len(rest) < 4 {
			return "usage: `splatfest reward preview|propose <s1|s2|s3> <fest_id> <item_id> [min_matches] [reason...]`"
		}
		action := strings.ToLower(rest[0])
		if action != "preview" && action != "propose" {
			return "usage: `splatfest reward preview|propose <s1|s2|s3> <fest_id> <item_id> [min_matches] [reason...]`"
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
			reason = fmt.Sprintf("%s Splatfest %s reward", strings.ToUpper(rest[1]), rest[2])
		}
		plan := publisher.SplatfestRewardPlan{
			Game:       rest[1],
			FestID:     rest[2],
			ItemID:     rest[3],
			MinMatches: minMatches,
			Reason:     reason,
		}
		prev, err := b.splatfest.PreviewRewardGrant(ctx, plan)
		if err != nil {
			return "reward preview failed: " + err.Error()
		}
		if action == "preview" {
			return fmt.Sprintf("reward preview (`%s` #%s -> `%s`): %d eligible (%d participants, %d unlinked, min %d match(es))",
				prev.Game, prev.FestID, prev.ItemID, prev.EligibleCount, prev.TotalParticipants, prev.UnlinkedCount, prev.MinMatches)
		}
		if b.publisher == nil {
			return "publishing is not configured"
		}
		a := publisher.Action{
			Tool:            publisher.ToolSplatfestReward,
			Category:        publisher.CatSplatfest,
			EventID:         "splatfest:reward:" + prev.Plan.Game + ":" + prev.Plan.FestID + ":" + prev.Plan.ItemID,
			SplatfestReward: &prev.Plan,
		}
		out, err := b.publisher.Submit(ctx, publisher.Staff("discord:"+in.AuthorID), a, false)
		if err != nil {
			return "failed to queue Splatfest reward draft: " + err.Error()
		}
		return fmt.Sprintf("reward preview OK (%d eligible); queued draft `%s`\nApprove with `%s splatfest approve %s`",
			prev.EligibleCount, out.DraftID, b.prefix, out.DraftID)

	case "poll":
		sum, err := b.splatfest.PollOnce(ctx, time.Time{})
		if err != nil {
			return "poll failed: " + err.Error()
		}
		if sum.Baselined {
			return "splatfest watcher baselined silently"
		}
		msg := fmt.Sprintf("splatfest poll complete: %d posted", sum.Posted)
		if len(sum.Errors) > 0 {
			msg += "; errors: " + strings.Join(sum.Errors, "; ")
		}
		return msg

	case "cancel":
		if len(rest) < 2 || strings.ToLower(rest[0]) != "s3" {
			return "usage: `splatfest cancel s3 <id>`"
		}
		if err := b.splatfest.CancelS3(ctx, "staff:discord:"+in.AuthorID, rest[1]); err != nil {
			return "cancel failed: " + err.Error()
		}
		return fmt.Sprintf("cancelled Splatoon 3 Splatfest `%s`", rest[1])
	}

	return fmt.Sprintf("unknown splatfest command %q — %s", sub, splatfestUsage)
}

func formatSplatfestStatus(ctx context.Context, sf SplatfestAdmin, game string, staff bool) string {
	snap, err := sf.Snapshot(ctx, game)
	if err != nil {
		if staff {
			return err.Error()
		}
		return "Splatfest status is temporarily unavailable."
	}
	order := []string{"s1", "s2", "s3"}
	if game != "" {
		order = []string{game}
	}
	var sb strings.Builder
	for _, k := range order {
		g, ok := snap.Games[k]
		if !ok {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "**%s**", g.Label)
		switch {
		case !g.Configured:
			if staff {
				sb.WriteString(" — not configured")
			} else {
				sb.WriteString(" — temporarily unavailable")
			}
			continue
		case !g.Reachable:
			if staff {
				fmt.Fprintf(&sb, " — unreachable (%s)", g.Error)
			} else {
				sb.WriteString(" — temporarily unavailable")
			}
			continue
		}
		if g.Current == nil {
			sb.WriteString("\nno active or recorded Splatfest")
		} else {
			f := g.Current
			if staff {
				fmt.Fprintf(&sb, "\n%s (`%s`, phase **%s**)", f.Title, f.ID, f.Phase)
			} else {
				title := strings.TrimSpace(f.Title)
				if title == "" || title == f.ID || strings.HasPrefix(title, "Splatfest #") {
					title = "Splatfest"
				}
				fmt.Fprintf(&sb, "\n%s (phase **%s**)", title, f.Phase)
			}
			if len(f.Teams) > 0 {
				var parts []string
				for _, t := range f.Teams {
					if !staff && isPlaceholderSplatfestTeam(t.Name) {
						continue
					}
					parts = append(parts, fmt.Sprintf("%s: %d", t.Name, t.Participants))
				}
				if len(parts) > 0 {
					fmt.Fprintf(&sb, "\nteams: %s", strings.Join(parts, ", "))
				}
			}
			if f.TotalMatches > 0 {
				fmt.Fprintf(&sb, " · %d matches", f.TotalMatches)
			}
			if f.LeaderName != "" && (staff || !isPlaceholderSplatfestTeam(f.LeaderName)) {
				fmt.Fprintf(&sb, " · leading: **%s**", f.LeaderName)
			}
		}
		if staff && g.PublishNote != "" {
			fmt.Fprintf(&sb, "\nnote: %s", g.PublishNote)
		}
	}
	return sb.String()
}

func isPlaceholderSplatfestTeam(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "alpha", "bravo", "charlie", "team_alpha", "team_bravo", "team_charlie", "0", "1", "2":
		return true
	}
	return false
}

func formatSplatfestResults(ctx context.Context, sf SplatfestAdmin, game, id string) string {
	snap, err := sf.Snapshot(ctx, game)
	if err != nil {
		return err.Error()
	}
	keys := make([]string, 0, len(snap.Games))
	for k := range snap.Games {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		g := snap.Games[k]
		if !g.Reachable {
			continue
		}
		for _, f := range g.Fests {
			if id != "" && f.ID != id {
				continue
			}
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "**%s** `%s` (%s, %s)", g.Label, f.ID, f.Title, f.Phase)
			if f.TotalMatches > 0 || f.TotalParticipants > 0 {
				fmt.Fprintf(&sb, " — %d players, %d matches", f.TotalParticipants, f.TotalMatches)
			}
			for _, t := range f.Teams {
				fmt.Fprintf(&sb, "\n  • %s: %d players, %d wins (%.1f%%), score %d", t.Name, t.Participants, t.Wins, t.WinPercent, t.Score)
			}
			if f.LeaderName != "" {
				fmt.Fprintf(&sb, "\n  leader: **%s**", f.LeaderName)
			}
		}
	}
	if sb.Len() == 0 {
		return "no matching Splatfest results found"
	}
	return sb.String()
}

func parseSplatfestPlanArgs(args []string) (publisher.SplatfestPlan, error) {
	if len(args) == 0 {
		return publisher.SplatfestPlan{}, fmt.Errorf("specify game (`s1`, `s2`, or `s3`)")
	}
	game := strings.ToLower(args[0])
	switch game {
	case "s1":
		if len(args) != 9 {
			return publisher.SplatfestPlan{}, fmt.Errorf("usage: `splatfest dry-run|propose s1 <id> <teamA> <teamB> <stages_csv> <announce> <start> <end> <result>`")
		}
		var stages []int
		for _, raw := range strings.Split(args[4], ",") {
			n, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil {
				return publisher.SplatfestPlan{}, fmt.Errorf("bad stage id %q", raw)
			}
			stages = append(stages, n)
		}
		ann, err := time.Parse(time.RFC3339, args[5])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad announce timestamp: %w", err)
		}
		start, err := time.Parse(time.RFC3339, args[6])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad start timestamp: %w", err)
		}
		end, err := time.Parse(time.RFC3339, args[7])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad end timestamp: %w", err)
		}
		res, err := time.Parse(time.RFC3339, args[8])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad result timestamp: %w", err)
		}
		plan := publisher.SplatfestPlan{
			Game:     "s1",
			ID:       args[1],
			Teams:    []string{args[2], args[3]},
			Stages:   stages,
			Announce: ann,
			Start:    start,
			End:      end,
			Result:   &res,
		}
		if err := plan.Validate(); err != nil {
			return publisher.SplatfestPlan{}, err
		}
		return plan, nil

	case "s3":
		if len(args) != 10 && len(args) != 11 {
			return publisher.SplatfestPlan{}, fmt.Errorf("usage: `splatfest dry-run|propose s3 <id> <game_data> <rev> <teams_csv> <open> <start> <mid> <end> <close> [regions_csv]`")
		}
		openT, err := time.Parse(time.RFC3339, args[5])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad open timestamp: %w", err)
		}
		start, err := time.Parse(time.RFC3339, args[6])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad start timestamp: %w", err)
		}
		mid, err := time.Parse(time.RFC3339, args[7])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad mid timestamp: %w", err)
		}
		end, err := time.Parse(time.RFC3339, args[8])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad end timestamp: %w", err)
		}
		cls, err := time.Parse(time.RFC3339, args[9])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad close timestamp: %w", err)
		}
		var regions []string
		if len(args) == 11 {
			for _, r := range strings.Split(args[10], ",") {
				if r = strings.TrimSpace(r); r != "" {
					regions = append(regions, r)
				}
			}
		}
		plan := publisher.SplatfestPlan{
			Game:             "s3",
			ID:               args[1],
			GameData:         args[2],
			GameDataRevision: args[3],
			Teams:            strings.Split(args[4], ","),
			Regions:          regions,
			Announce:         openT,
			Start:            start,
			Mid:              &mid,
			End:              end,
			Close:            &cls,
		}
		if err := plan.Validate(); err != nil {
			return publisher.SplatfestPlan{}, err
		}
		return plan, nil

	case "s2":
		if len(args) != 8 {
			return publisher.SplatfestPlan{}, fmt.Errorf("usage: `splatfest dry-run|propose s2 <id> <teamA> <teamB> <announce> <start> <end> <result>`")
		}
		ann, err := time.Parse(time.RFC3339, args[4])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad announce timestamp: %w", err)
		}
		start, err := time.Parse(time.RFC3339, args[5])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad start timestamp: %w", err)
		}
		end, err := time.Parse(time.RFC3339, args[6])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad end timestamp: %w", err)
		}
		res, err := time.Parse(time.RFC3339, args[7])
		if err != nil {
			return publisher.SplatfestPlan{}, fmt.Errorf("bad result timestamp: %w", err)
		}
		plan := publisher.SplatfestPlan{
			Game:     "s2",
			ID:       args[1],
			Teams:    []string{args[2], args[3]},
			Announce: ann,
			Start:    start,
			End:      end,
			Result:   &res,
		}
		if err := plan.Validate(); err != nil {
			return publisher.SplatfestPlan{}, err
		}
		return plan, nil

	default:
		return publisher.SplatfestPlan{}, fmt.Errorf("game %q does not support proposing/dry-run (use s1, s2, or s3)", game)
	}
}

func splitSplatfestQuotedArgs(content string) []string {
	if !strings.ContainsAny(content, `"'`) {
		return nil
	}
	tokens := splitQuoted(content)
	for i, tok := range tokens {
		if strings.EqualFold(tok, "splatfest") && i+1 < len(tokens) {
			return tokens[i+1:]
		}
	}
	return nil
}

func splitQuoted(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	inTok := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			inTok = true
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			inTok = true
		case ' ', '\t', '\n', '\r':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteByte(c)
			inTok = true
		}
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}
