package splatfest

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"pakka/internal/publisher"
)

func (s *Service) resolveRewardTargets(ctx context.Context, plan publisher.SplatfestRewardPlan) (RewardGrantPreview, []RewardIdentity, error) {
	if err := plan.Validate(); err != nil {
		return RewardGrantPreview{}, nil, err
	}
	var (
		parts    []SplatfestParticipant
		unlinked int
		err      error
	)
	switch plan.Game {
	case "s1":
		parts, unlinked, err = s.s1.Participants(ctx, plan.FestID)
	case "s2":
		parts, unlinked, err = s.s2.Participants(ctx, plan.FestID)
	case "s3":
		parts, unlinked, err = s.s3.Participants(ctx, plan.FestID)
	default:
		return RewardGrantPreview{}, nil, fmt.Errorf("%w: unsupported game %q", publisher.ErrBadAction, plan.Game)
	}
	if err != nil {
		return RewardGrantPreview{}, nil, err
	}

	snap, _ := s.Snapshot(ctx, plan.Game)
	gs := snap.Games[plan.Game]
	var fest *FestStatus
	for i := range gs.Fests {
		if gs.Fests[i].ID == plan.FestID {
			fest = &gs.Fests[i]
			break
		}
	}

	prev := RewardGrantPreview{
		OK:                true,
		Game:              plan.Game,
		FestID:            plan.FestID,
		ItemID:            plan.ItemID,
		Kind:              plan.Kind,
		Reason:            plan.Reason,
		MinMatches:        plan.MinMatches,
		WinnerOnly:        plan.WinnerOnly,
		Team:              plan.Team,
		TotalParticipants: len(parts),
		UnlinkedCount:     unlinked,
		CanGrant:          s.rewards != nil && s.rewards.Configured(),
		Plan:              plan,
	}
	if fest != nil {
		prev.FestTitle = fest.Title
		prev.WinningTeam = fest.LeaderName
	}

	teamMatch := func(participantTeam, filter string) bool {
		pt := strings.ToLower(strings.TrimSpace(participantTeam))
		f := strings.ToLower(strings.TrimSpace(filter))
		if f == "" {
			return true
		}
		if pt == f {
			return true
		}
		if fest != nil {
			for _, t := range fest.Teams {
				idxStr := strconv.Itoa(t.Index)
				if (pt == idxStr || strings.EqualFold(pt, t.ID) || strings.EqualFold(pt, t.Name)) &&
					(f == idxStr || strings.EqualFold(f, t.ID) || strings.EqualFold(f, t.Name)) {
					return true
				}
			}
		}
		return false
	}

	filterTeam := plan.Team
	if plan.WinnerOnly {
		if fest == nil || fest.LeaderIndex == nil {
			return prev, nil, fmt.Errorf("%w: %s Splatfest %s has no decided winning team yet", publisher.ErrBadAction, plan.Game, plan.FestID)
		}
		filterTeam = fest.Teams[*fest.LeaderIndex].ID
		if filterTeam == "" {
			filterTeam = fest.LeaderName
		}
		if prev.WinningTeam == "" {
			prev.WinningTeam = fest.Teams[*fest.LeaderIndex].Name
		}
	}

	seen := map[string]bool{}
	identities := make([]RewardIdentity, 0, len(parts))
	for _, p := range parts {
		if p.Matches < int64(plan.MinMatches) {
			continue
		}
		if !teamMatch(p.Team, filterTeam) {
			continue
		}
		key := p.Namespace + "/" + p.Subject
		if seen[key] {
			continue
		}
		seen[key] = true
		identities = append(identities, RewardIdentity{Namespace: p.Namespace, Subject: p.Subject})
		if len(prev.Sample) < 10 {
			prev.Sample = append(prev.Sample, p)
		}
	}
	prev.EligibleCount = len(identities)
	if !prev.CanGrant {
		prev.Note = "Set PAKKA_REWARDS_URL and PAKKA_REWARDS_ADMIN_KEY to enable Rewards grants."
	}
	return prev, identities, nil
}

// PreviewRewardGrant computes eligible participants without granting items in Rewards.
func (s *Service) PreviewRewardGrant(ctx context.Context, plan publisher.SplatfestRewardPlan) (RewardGrantPreview, error) {
	prev, _, err := s.resolveRewardTargets(ctx, plan)
	return prev, err
}

// GrantRewards executes a staff-approved Rewards grant batch across eligible Splatfest participants.
func (s *Service) GrantRewards(ctx context.Context, actor string, plan publisher.SplatfestRewardPlan) (publisher.Result, error) {
	if s.rewards == nil || !s.rewards.Configured() {
		return publisher.Result{}, publisher.ErrNotConfigured
	}
	prev, identities, err := s.resolveRewardTargets(ctx, plan)
	if err != nil {
		return publisher.Result{}, err
	}
	sum, err := s.rewards.GrantIdentities(ctx, actor, prev.Plan.Kind, prev.Plan.ItemID, prev.Plan.Reason, identities)
	if err != nil {
		return publisher.Result{}, fmt.Errorf("rewards grant: %w", err)
	}
	return publisher.Result{
		Status: "published",
		Refs: map[string]string{
			"game":          prev.Plan.Game,
			"fest":          prev.Plan.FestID,
			"item":          prev.Plan.ItemID,
			"granted":       strconv.Itoa(sum.Granted),
			"already_owned": strconv.Itoa(sum.AlreadyOwned),
			"unknown":       strconv.Itoa(len(sum.Unknown)),
		},
	}, nil
}
