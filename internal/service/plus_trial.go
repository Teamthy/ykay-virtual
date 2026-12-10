package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/domain/plus"
)

// StartTrial grants the one-time free trial of a plan.
//
// Rules (all enforced server-side):
//   - the plan must be active and actually offer a trial (TrialDays > 0);
//   - one trial per account, ever — any earlier subscription (trial, paid,
//     cancelled or expired) disqualifies;
//   - access ends when the trial ends. Continuing requires a paid order
//     (PurchasePlus → settlement); nothing here grants a paid term.
func (s *PlusService) StartTrial(ctx context.Context, userID uuid.UUID, planCode string) (*plus.Subscription, error) {
	if s.repo == nil {
		return nil, errorsPlusUnavailable()
	}
	plan, err := s.repo.GetPlanByCode(ctx, planCode)
	if err != nil || !plan.IsActive {
		return nil, fmt.Errorf("%w: unknown plan", domain.ErrInvalidInput)
	}
	if plan.TrialDays <= 0 {
		return nil, fmt.Errorf("%w: this plan has no free trial - purchase it to activate", domain.ErrConflict)
	}
	used, err := s.repo.HasEverSubscribed(ctx, userID)
	if err != nil {
		return nil, err
	}
	if used {
		return nil, fmt.Errorf("%w: the free trial has already been used on this account - purchase a plan to continue", domain.ErrConflict)
	}
	now := s.now().UTC()
	trialEnds := now.AddDate(0, 0, plan.TrialDays)
	sub := &plus.Subscription{
		UserID: userID, PlanCode: planCode, Status: plus.SubTrial,
		StartedAt: now, TrialEndsAt: &trialEnds, EndsAt: trialEnds, AutoRenew: false,
	}
	if err := s.repo.Activate(ctx, sub); err != nil {
		return nil, err
	}
	_ = s.audit.LogStateChange(ctx, &userID, identity.AuditCreate, "plus_subscription",
		&sub.ID, nil, map[string]any{"plan": planCode, "trial": true, "ends_at": trialEnds}, nil, nil)
	return sub, nil
}
