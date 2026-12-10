// Package practice — the CBT practice-exam engine: tutor-authored exams,
// timed student attempts, auto-scoring and review. Mirrors the model used by
// real school/college exam systems (paper → sitting → marking → review).
package practice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ykay-virtual/internal/domain"

	"github.com/google/uuid"
)

// Exam statuses.
const (
	StatusActive   = "ACTIVE"
	StatusArchived = "ARCHIVED"
)

// Sentinel errors — mapped to API errors by the transport layer.
var (
	ErrNotFound         = errors.New("practice exam not found")
	ErrNotOwner         = errors.New("practice exam does not belong to this tutor")
	ErrNotAvailable     = errors.New("this practice exam is not available to you")
	ErrAttemptNotFound  = errors.New("attempt not found")
	ErrAttemptSubmitted = errors.New("attempt already submitted")
	ErrAttemptNotMarked = errors.New("attempt is still in progress")
	// ErrExamHasAttempts — the exam has student attempts, so its question set
	// is frozen: questions may not be added, removed, reordered or re-keyed
	// (correct answer / number of options), because stored answers are keyed
	// by question id and scores were computed against that key. Wording-only
	// edits are still allowed. Wraps domain.ErrConflict (HTTP 409).
	ErrExamHasAttempts = fmt.Errorf("%w: this exam already has student attempts — its questions can no longer be added, removed, reordered or re-keyed (wording-only edits are allowed); create a new exam for structural changes", domain.ErrConflict)
)

// ReconcileQuestionIDs — gives the incoming question list STABLE ids against
// the stored one, in place (H4). Editing an exam used to mint a fresh UUID
// for every question on every save; attempts store answers keyed by question
// id, so a wording fix made every in-flight sitting score 0 and blanked the
// answers in every historic review.
//
// Matching: a question keeps the id the client supplied when that id exists
// on this exam; otherwise it takes over the id of the stored question at the
// same position (when nobody else claimed it); otherwise it is genuinely new
// and gets a fresh id. Unknown client-supplied ids are never trusted.
func ReconcileQuestionIDs(existing []Question, incoming []Question) {
	byID := make(map[uuid.UUID]bool, len(existing))
	byPos := make(map[int]uuid.UUID, len(existing))
	for _, q := range existing {
		byID[q.ID] = true
		byPos[q.Position] = q.ID
	}
	claimed := make(map[uuid.UUID]bool, len(incoming))
	for i := range incoming {
		if id := incoming[i].ID; id != uuid.Nil && byID[id] && !claimed[id] {
			claimed[id] = true
		} else {
			incoming[i].ID = uuid.Nil
		}
	}
	for i := range incoming {
		if incoming[i].ID != uuid.Nil {
			continue
		}
		if id, ok := byPos[incoming[i].Position]; ok && !claimed[id] {
			incoming[i].ID = id
			claimed[id] = true
			continue
		}
		incoming[i].ID = uuid.New()
	}
}

// StructuralChange reports whether `incoming` (ids already reconciled)
// differs from `existing` in a way that would invalidate stored attempts:
// a question added or removed, moved to another position, a different
// correct answer, or a different number of options.
func StructuralChange(existing []Question, incoming []Question) bool {
	if len(existing) != len(incoming) {
		return true
	}
	cur := make(map[uuid.UUID]Question, len(existing))
	for _, q := range existing {
		cur[q.ID] = q
	}
	for _, q := range incoming {
		old, ok := cur[q.ID]
		if !ok || old.Position != q.Position || old.CorrectIndex != q.CorrectIndex || len(old.Options) != len(q.Options) {
			return true
		}
	}
	return false
}

// Exam — one tutor-authored paper.
type Exam struct {
	ID              uuid.UUID
	TutorID         uuid.UUID
	Subject         string
	Title           string
	Description     string
	DurationMinutes int
	PassingScore    int // percent
	CohortID        *uuid.UUID
	Status          string
	// Premium — part of the YK-Virtual Plus CBT vault (migration 000066). Premium
	// exams are only accessible to users with an active Plus subscription.
	Premium   bool
	Questions []Question
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Question — one item with options and the correct answer.
type Question struct {
	ID           uuid.UUID
	ExamID       uuid.UUID
	Position     int
	Text         string
	Options      []string
	CorrectIndex int
	Explanation  string
}

// Attempt — one timed sitting by one student.
type Attempt struct {
	ID          uuid.UUID
	ExamID      uuid.UUID
	StudentID   uuid.UUID
	StartedAt   time.Time
	ExpiresAt   time.Time
	SubmittedAt *time.Time
	Answers     map[string]int
	Score       *int
	Passed      *bool
}

// Repository — persistence for exams, questions and attempts.
// Implementations: internal/repository/postgres, internal/repository/memory.
type Repository interface {
	CreateExam(ctx context.Context, e *Exam) error
	// UpdateExam — atomic (one transaction): exam row + questions. Question
	// ids are kept stable (ReconcileQuestionIDs) and, once the exam has any
	// attempt, a structural change is refused with ErrExamHasAttempts.
	UpdateExam(ctx context.Context, e *Exam) error
	// DeleteExam — hard-deletes an exam nobody has attempted; an exam WITH
	// attempts is archived instead (status ARCHIVED) so student results,
	// reviews and dashboards keep their data.
	DeleteExam(ctx context.Context, id uuid.UUID) error
	GetExam(ctx context.Context, id uuid.UUID) (*Exam, error)
	ListByTutor(ctx context.Context, tutorID uuid.UUID) ([]Exam, error)
	ListActive(ctx context.Context) ([]Exam, error)

	CreateAttempt(ctx context.Context, a *Attempt) error
	// UpdateAttempt — records the submission. Compare-and-set on
	// "not yet submitted": a second (concurrent or repeated) submit returns
	// ErrAttemptSubmitted and never overwrites the stored answers/score.
	UpdateAttempt(ctx context.Context, a *Attempt) error
	GetAttempt(ctx context.Context, id uuid.UUID) (*Attempt, error)
	GetOpenAttempt(ctx context.Context, studentID, examID uuid.UUID) (*Attempt, error)
	ListAttemptsByStudent(ctx context.Context, studentID uuid.UUID, limit int) ([]Attempt, error)
	ListAttemptsByExam(ctx context.Context, examID uuid.UUID, limit int) ([]Attempt, error)
}
