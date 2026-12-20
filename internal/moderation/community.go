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
	Remove   bool   `json:"remove,omitempty"`
	Ban      bool   `json:"ban,omitempty"`
}

func (s *Service) AssessCommunity(ctx context.Context, msg Message) (CommunityAssessment, error) {
	return s.AssessCommunityWithContext(ctx, msg, nil)
}

func sanitizeCommunityMessage(m Message) Message {
	m.Source = "openpak-chat"
	m.Gateway = false
	m.GuildID = ""
	m.BotChannelKind = ""
	m.TargetsBot = false
	m.AuthorBot = false
	return m
}

func (s *Service) AssessCommunityWithContext(ctx context.Context, msg Message, recent []Message) (CommunityAssessment, error) {
	if s == nil || s.screener == nil {
		return CommunityAssessment{}, errors.New("monitor unavailable")
	}
	msg = sanitizeCommunityMessage(msg)
	var cleanRecent []Message
	if len(recent) > 0 {
		cleanRecent = make([]Message, len(recent))
		for i, r := range recent {
			cleanRecent[i] = sanitizeCommunityMessage(r)
		}
	}
	screen, cancel := context.WithTimeout(ctx, 45*time.Second)
	first, err := s.screener.Screen(screen, msg, cleanRecent)
	cancel()
	if err != nil {
		return CommunityAssessment{}, err
	}
	first = normalizeAssessment(first)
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
	final, err := s.decider.Decide(check, msg, cleanRecent, first)
	if err != nil {
		return review, nil
	}
	final = normalizeAssessment(final)
	if !final.Flag {
		if first.Category == "self_harm" || first.Category == "piracy" || first.Category == "bot_spam" {
			return CommunityAssessment{Decision: "clear"}, nil
		}
		return review, nil
	}
	confirmedCase := Case{
		Confirmed:       true,
		Severity:        final.Severity,
		Category:        final.Category,
		SuggestedAction: final.SuggestedAction,
	}
	if isPiracyDistribution(confirmedCase) {
		return CommunityAssessment{Decision: "urgent", Category: "piracy", Remove: true, Ban: true}, nil
	}
	if final.Category == "piracy" && autoWarn(confirmedCase) {
		return CommunityAssessment{Decision: "warning_review", Category: "piracy", Remove: true}, nil
	}
	if final.Severity == SeverityHigh {
		return CommunityAssessment{Decision: "urgent", Category: final.Category, Remove: true}, nil
	}
	if first.SuggestedAction == SuggestWarn && first.Category == final.Category && autoWarn(confirmedCase) {
		return CommunityAssessment{Decision: "warning_review", Category: final.Category}, nil
	}
	decision := "review"
	if first.Severity == SeverityHigh {
		decision = "urgent"
	}
	return CommunityAssessment{Decision: decision, Category: final.Category, Remove: final.Category == "piracy"}, nil
}
