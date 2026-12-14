package moderation

import (
	"context"
	"errors"
	"time"
)

// CommunityAssessment contains no free text. Community owns the report,
// visibility and any subsequent action. Never forward a native message into
// the Discord review sink, even if a Discord gateway is also configured.
type CommunityAssessment struct {
	Decision string `json:"decision"`
	Category string `json:"category,omitempty"`
}

func (s *Service) AssessCommunity(ctx context.Context, msg Message) (CommunityAssessment, error) {
	if s == nil || s.screener == nil {
		return CommunityAssessment{}, errors.New("monitor unavailable")
	}
	msg.Source = "openpak-chat"
	msg.Gateway = false
	msg.GuildID = ""
	screen, cancel := context.WithTimeout(ctx, 45*time.Second)
	first, err := s.screener.Screen(screen, msg, nil)
	cancel()
	if err != nil {
		return CommunityAssessment{}, err
	}
	if !first.Flag {
		return CommunityAssessment{Decision: "clear"}, nil
	}
	review := CommunityAssessment{Decision: "review"}
	if first.Severity == SeverityHigh {
		review.Decision = "urgent"
	}
	if s.decider == nil {
		return review, nil
	}
	check, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	final, err := s.decider.Decide(check, msg, nil, first)
	if err != nil || !final.Flag || first.Severity == SeverityHigh {
		return review, nil
	}
	if final.Severity == SeverityHigh {
		return CommunityAssessment{Decision: "urgent"}, nil
	}
	if first.SuggestedAction == SuggestWarn && first.Category == final.Category &&
		autoWarn(Case{Confirmed: true, Severity: final.Severity, Category: final.Category, SuggestedAction: final.SuggestedAction}) {
		return CommunityAssessment{Decision: "warning_review", Category: final.Category}, nil
	}
	return review, nil
}
