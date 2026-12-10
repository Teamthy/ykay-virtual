package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/booking"
)

// WithCohorts wires cohort lookups so cohort-scoped exams can be checked
// against the cohort's tutor.
func (s *PracticeExamService) WithCohorts(c booking.CohortRepository) *PracticeExamService {
	s.cohorts = c
	return s
}

// AuthorizeCohortTarget — a tutor may only attach an exam to a cohort they
// teach. Without this any tutor could push papers into another tutor's
// class by passing its cohort_id. Cohort-less exams are open to all
// students, which is why authoring itself requires an APPROVED tutor
// (enforced at the handler).
func (s *PracticeExamService) AuthorizeCohortTarget(ctx context.Context, tutorProfileID uuid.UUID, cohortID *uuid.UUID, isAdmin bool) error {
	if cohortID == nil || isAdmin {
		return nil
	}
	if s.cohorts == nil {
		return fmt.Errorf("%w: cohort-scoped exams are not available", domain.ErrForbidden)
	}
	c, err := s.cohorts.GetByID(ctx, *cohortID)
	if err != nil {
		return err
	}
	if c.TutorProfileID == nil || *c.TutorProfileID != tutorProfileID {
		return fmt.Errorf("%w: you can only publish exams to a cohort you teach", domain.ErrForbidden)
	}
	return nil
}
