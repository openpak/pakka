package liveevents

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"pakka/internal/publisher"
	"pakka/internal/splatfest"
)

const previewSampleLimit = 25

// PreviewRewardGrant resolves participants for a live event and reports how many match filter rules.
func (s *Service) PreviewRewardGrant(ctx context.Context, plan publisher.EventRewardPlan) (RewardGrantPreview, error) {
	if err := plan.Validate(); err != nil {
		return RewardGrantPreview{}, err
	}
	if s.rewards == nil || !s.rewards.Configured() {
		return RewardGrantPreview{}, fmt.Errorf("rewards service is not configured")
	}
	meta, _ := MetaFor(plan.Kind)
	if !meta.RewardsSupported {
		return RewardGrantPreview{}, fmt.Errorf("%s does not track online participants for automated reward grants", plan.Kind)
	}
	rewardKind := strings.TrimSpace(plan.RewardKind)
	if rewardKind == "" {
		rewardKind = "badge"
	}
	minMatches := plan.MinMatches
	if minMatches < 1 {
		minMatches = 1
	}

	participants, unlinked, title, winningTeam, teamNames, err := s.fetchParticipantsAndWinner(ctx, plan)
	if err != nil {
		return RewardGrantPreview{}, err
	}

	teamFilter := strings.TrimSpace(plan.Team)
	if plan.WinnerOnly {
		if winningTeam == "" {
			return RewardGrantPreview{}, fmt.Errorf("%s %s has no team winner recorded yet", plan.Kind, plan.EventID)
		}
		teamFilter = winningTeam
	} else if teamFilter != "" {
		teamFilter = normalizeTeamFilter(plan.Kind, teamFilter, teamNames)
	}

	filtered := filterParticipants(participants, minMatches, teamFilter)
	canGrant := len(filtered) > 0 && s.rewards.Configured()
	var note string
	switch {
	case len(filtered) == 0 && unlinked > 0:
		note = fmt.Sprintf("0 grantable accounts (%d players have not linked OpenPak Account yet)", unlinked)
	case len(filtered) == 0:
		note = "no participants matched the filters"
	case unlinked > 0:
		note = fmt.Sprintf("%d participants have no linked OpenPak Account and will be skipped", unlinked)
	}

	sample := filtered
	if len(sample) > previewSampleLimit {
		sample = sample[:previewSampleLimit]
	}
	normalized := plan
	normalized.RewardKind = rewardKind
	normalized.MinMatches = minMatches

	return RewardGrantPreview{
		OK:                true,
		Kind:              plan.Kind,
		EventID:           plan.EventID,
		EventTitle:        title,
		Season:            plan.Season,
		ItemID:            plan.ItemID,
		RewardKind:        rewardKind,
		Reason:            plan.Reason,
		MinMatches:        minMatches,
		WinnerOnly:        plan.WinnerOnly,
		Team:              plan.Team,
		WinningTeam:       winningTeam,
		TotalParticipants: len(participants),
		EligibleCount:     len(filtered),
		UnlinkedCount:     unlinked,
		CanGrant:          canGrant,
		Note:              note,
		Sample:            sample,
		Plan:              normalized,
	}, nil
}

// GrantRewards executes a staff-approved batch item/badge grant against OpenPak Rewards.
func (s *Service) GrantRewards(ctx context.Context, actor string, plan publisher.EventRewardPlan) (publisher.Result, error) {
	if err := plan.Validate(); err != nil {
		return publisher.Result{}, err
	}
	if s.rewards == nil || !s.rewards.Configured() {
		return publisher.Result{}, fmt.Errorf("rewards service is not configured")
	}
	meta, _ := MetaFor(plan.Kind)
	if !meta.RewardsSupported {
		return publisher.Result{}, fmt.Errorf("%s does not support automated reward grants", plan.Kind)
	}
	rewardKind := strings.TrimSpace(plan.RewardKind)
	if rewardKind == "" {
		rewardKind = "badge"
	}
	minMatches := plan.MinMatches
	if minMatches < 1 {
		minMatches = 1
	}

	participants, _, _, winningTeam, teamNames, err := s.fetchParticipantsAndWinner(ctx, plan)
	if err != nil {
		return publisher.Result{}, err
	}
	teamFilter := strings.TrimSpace(plan.Team)
	if plan.WinnerOnly {
		if winningTeam == "" {
			return publisher.Result{}, fmt.Errorf("%s %s has no team winner recorded yet", plan.Kind, plan.EventID)
		}
		teamFilter = winningTeam
	} else if teamFilter != "" {
		teamFilter = normalizeTeamFilter(plan.Kind, teamFilter, teamNames)
	}
	filtered := filterParticipants(participants, minMatches, teamFilter)
	if len(filtered) == 0 {
		return publisher.Result{}, fmt.Errorf("no eligible participants matched filters for %s %s", plan.Kind, plan.EventID)
	}

	seen := map[string]bool{}
	identities := make([]splatfest.RewardIdentity, 0, len(filtered))
	for _, p := range filtered {
		key := p.Namespace + "\x00" + p.Subject
		if seen[key] {
			continue
		}
		seen[key] = true
		identities = append(identities, splatfest.RewardIdentity{
			Namespace: p.Namespace,
			Subject:   p.Subject,
		})
	}

	summary, err := s.rewards.GrantIdentities(ctx, actor, rewardKind, plan.ItemID, plan.Reason, identities)
	if err != nil {
		return publisher.Result{}, err
	}
	return publisher.Result{
		Status: "granted",
		Refs: map[string]string{
			"kind":          plan.Kind,
			"event_id":      plan.EventID,
			"item":          plan.ItemID,
			"reward_kind":   rewardKind,
			"total_sent":    strconv.Itoa(summary.TotalSent),
			"granted":       strconv.Itoa(summary.Granted),
			"already_owned": strconv.Itoa(summary.AlreadyOwned),
			"errors":        strconv.Itoa(summary.Errors),
			"unknown":       strconv.Itoa(len(summary.Unknown)),
		},
	}, nil
}

func (s *Service) fetchParticipantsAndWinner(ctx context.Context, plan publisher.EventRewardPlan) (participants []RewardParticipant, unlinked int, title, winningTeam string, teamNames [2]string, err error) {
	switch plan.Kind {
	case KindS3BigRun, KindS3EggstraWork, KindS3Challenge:
		if s.s3 == nil {
			return nil, 0, "", "", teamNames, fmt.Errorf("splatoon 3 client is not configured")
		}
		if plan.WinnerOnly {
			return nil, 0, "", "", teamNames, fmt.Errorf("winner_only is only supported for team events")
		}
		participants, unlinked, err = s.s3.Participants(ctx, plan.Kind, plan.EventID)
		if err != nil {
			return nil, 0, "", "", teamNames, err
		}
		if stMap, sErr := s.s3.Status(ctx); sErr == nil {
			title = findEventTitle(stMap[plan.Kind].Events, plan.EventID)
		}
		return participants, unlinked, title, "", teamNames, nil

	case KindMK8Cup, KindMK8DCup:
		mk := s.mkClient(plan.Kind)
		if mk == nil {
			return nil, 0, "", "", teamNames, fmt.Errorf("%s client is not configured", plan.Kind)
		}
		participants, unlinked, err = mk.Participants(ctx, plan.EventID, plan.Season)
		if err != nil {
			return nil, 0, "", "", teamNames, err
		}
		if t, tErr := mk.Tournament(ctx, plan.EventID, plan.Season); tErr == nil && (t.ID > 0 || t.Name != "" || len(t.TeamScores) > 0) {
			title = t.Name
			teamNames = [2]string{t.RedTeam, t.BlueTeam}
			winningTeam = mkWinnerTeam(t)
		} else if ks, sErr := mk.Status(ctx, s.now()); sErr == nil {
			for _, ev := range ks.Events {
				if ev.ID == plan.EventID {
					title = ev.Title
					teamNames = [2]string{ev.Extra["red_team"], ev.Extra["blue_team"]}
					winningTeam = ev.Extra["winner_team"]
					break
				}
			}
		}
		return participants, unlinked, title, winningTeam, teamNames, nil

	case KindArmsPartyCrash:
		if s.arms == nil {
			return nil, 0, "", "", teamNames, fmt.Errorf("arms client is not configured")
		}
		participants, err = s.arms.Participants(ctx, plan.EventID)
		if err != nil {
			return nil, 0, "", "", teamNames, err
		}
		if ks, sErr := s.arms.Status(ctx); sErr == nil {
			for _, ev := range ks.Events {
				if ev.ID == plan.EventID {
					title = ev.Title
					teamNames = [2]string{ev.Extra["fighter_a"], ev.Extra["fighter_b"]}
					winningTeam = ev.Extra["winner_team"]
					break
				}
			}
		}
		return participants, 0, title, winningTeam, teamNames, nil

	case KindT99MaximusCup:
		if s.t99 == nil {
			return nil, 0, "", "", teamNames, fmt.Errorf("tetris 99 client is not configured")
		}
		if plan.WinnerOnly {
			return nil, 0, "", "", teamNames, fmt.Errorf("winner_only is only supported for team events")
		}
		participants, err = s.t99.Participants(ctx, plan.EventID)
		if err != nil {
			return nil, 0, "", "", teamNames, err
		}
		if s.bcat != nil && s.bcat.CanPublish() {
			if ks, sErr := s.bcat.T99Status(ctx, s.now()); sErr == nil {
				title = findEventTitle(ks.Events, plan.EventID)
			}
		}
		return participants, 0, title, "", teamNames, nil

	default:
		return nil, 0, "", "", teamNames, fmt.Errorf("%s does not support reward grants", plan.Kind)
	}
}

func findEventTitle(events []EventSummary, id string) string {
	for _, ev := range events {
		if ev.ID == id {
			return ev.Title
		}
	}
	return ""
}

func normalizeTeamFilter(kind, team string, teamNames [2]string) string {
	t := strings.ToLower(strings.TrimSpace(team))
	if t == "" {
		return ""
	}
	switch kind {
	case KindMK8Cup, KindMK8DCup:
		switch {
		case t == "0" || t == "red" || (teamNames[0] != "" && strings.EqualFold(t, teamNames[0])):
			return "red"
		case t == "1" || t == "blue" || (teamNames[1] != "" && strings.EqualFold(t, teamNames[1])):
			return "blue"
		}
	case KindArmsPartyCrash:
		switch {
		case t == "0" || t == "a" || t == "fighter a" || (teamNames[0] != "" && strings.EqualFold(t, teamNames[0])):
			return "0"
		case t == "1" || t == "b" || t == "fighter b" || (teamNames[1] != "" && strings.EqualFold(t, teamNames[1])):
			return "1"
		}
	}
	return t
}

func filterParticipants(in []RewardParticipant, minMatches int, teamFilter string) []RewardParticipant {
	tf := strings.ToLower(strings.TrimSpace(teamFilter))
	out := make([]RewardParticipant, 0, len(in))
	for _, p := range in {
		if p.Matches < minMatches {
			continue
		}
		if tf != "" && strings.ToLower(strings.TrimSpace(p.Team)) != tf {
			continue
		}
		out = append(out, p)
	}
	return out
}
