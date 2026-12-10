package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/booking"
	"ykay-virtual/internal/domain/identity"

	"github.com/google/uuid"
)

// AuditLogRepo — persists every audit entry created by the AuditService.

type AuditLogRepo struct{ db TxQuerier }

// auditArchiveColumns — the explicit column list moved by ArchiveOlderThan.
// Never `SELECT *`: the two tables are altered by separate migrations, and a
// positional copy silently breaks (or writes values into the wrong columns)
// the moment their column order/sets drift apart.
const auditArchiveColumns = `id, actor_user_id, action, target_type, target_id,
	before_json, after_json, ip_address, request_id, trace_id, created_at`

// ArchiveOlderThan — G7.3: moves expired audit rows to audit_logs_archive
// in bounded batches.
//
// M12: each batch is ONE statement — the rows that are deleted are exactly
// the rows that are inserted (DELETE … RETURNING feeds the INSERT). The old
// code ran INSERT … SELECT … LIMIT n and then a separate DELETE … LIMIT n,
// each with its own ORDER BY created_at: rows sharing a created_at (bulk
// writes do) could sort differently between the two statements, so the
// DELETE removed rows the INSERT had never copied — audit history was
// destroyed. The id tiebreak makes the batch order total; SKIP LOCKED lets
// two workers archive concurrently without blocking or double-moving.
// Atomic per batch: a failure moves nothing from that batch.
func (r *AuditLogRepo) ArchiveOlderThan(ctx context.Context, cutoff time.Time, batchSize int) (int64, error) {
	if batchSize < 1 || batchSize > 10000 {
		batchSize = 1000
	}
	var moved int64
	for {
		var n int64
		err := r.db.QueryRowContext(ctx, `
			WITH moved AS (
				DELETE FROM audit_logs
				WHERE id IN (
					SELECT id FROM audit_logs
					WHERE created_at < $1
					ORDER BY created_at, id
					LIMIT $2
					FOR UPDATE SKIP LOCKED
				)
				RETURNING `+auditArchiveColumns+`
			), ins AS (
				INSERT INTO audit_logs_archive (`+auditArchiveColumns+`)
				SELECT `+auditArchiveColumns+` FROM moved
				ON CONFLICT (id) DO NOTHING
				RETURNING 1
			)
			SELECT (SELECT COUNT(*) FROM moved)`, cutoff, batchSize).Scan(&n)
		if err != nil {
			return moved, fmt.Errorf("archive audit logs: %w", err)
		}
		moved += n
		if n < int64(batchSize) {
			break
		}
	}
	return moved, nil
}

func NewAuditLogRepo(db TxQuerier) *AuditLogRepo { return &AuditLogRepo{db: db} }

func (r *AuditLogRepo) ListRecent(ctx context.Context, action, targetType string, limit int) ([]identity.AuditLog, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, actor_user_id, action, target_type, target_id, before_json, after_json, ip_address, request_id, trace_id, created_at
	      FROM audit_logs`
	args := []any{}
	where := []string{}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if action != "" {
		where = append(where, "action = "+arg(action))
	}
	if targetType != "" {
		where = append(where, "target_type = "+arg(targetType))
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY created_at DESC LIMIT " + arg(limit)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list recent audit logs: %w", err)
	}
	defer rows.Close()
	out := []identity.AuditLog{}
	for rows.Next() {
		var l identity.AuditLog
		var actorID, targetID sql.NullString
		var before, after, ip, reqID, traceID sql.NullString
		if err := rows.Scan(&l.ID, &actorID, &l.Action, &l.TargetType, &targetID, &before, &after,
			&ip, &reqID, &traceID, &l.CreatedAt); err != nil {
			return nil, err
		}
		if actorID.Valid {
			if id, err := uuid.Parse(actorID.String); err == nil {
				l.ActorUserID = &id
			}
		}
		if targetID.Valid {
			if id, err := uuid.Parse(targetID.String); err == nil {
				l.TargetID = &id
			}
		}
		if before.Valid {
			l.BeforeJSON = &before.String
		}
		if after.Valid {
			l.AfterJSON = &after.String
		}
		if ip.Valid {
			l.IPAddress = &ip.String
		}
		if reqID.Valid {
			l.RequestID = &reqID.String
		}
		if traceID.Valid {
			l.TraceID = &traceID.String
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *AuditLogRepo) Create(ctx context.Context, log *identity.AuditLog) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO audit_logs (actor_user_id, action, target_type, target_id, before_json, after_json, ip_address, request_id, trace_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id, created_at`,
		log.ActorUserID, log.Action, log.TargetType, log.TargetID,
		log.BeforeJSON, log.AfterJSON, log.IPAddress, log.RequestID, log.TraceID,
	).Scan(&log.ID, &log.CreatedAt)
	if err != nil {
		return fmt.Errorf("create audit log: %w", err)
	}
	return nil
}

func (r *AuditLogRepo) ListByTarget(ctx context.Context, targetType string, targetID uuid.UUID, limit int) ([]identity.AuditLog, error) {
	if limit < 1 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, actor_user_id, action, target_type, target_id, before_json, after_json, ip_address, request_id, trace_id, created_at
		FROM audit_logs WHERE target_type = $1 AND target_id = $2 ORDER BY created_at DESC LIMIT $3`,
		targetType, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()
	out := []identity.AuditLog{}
	for rows.Next() {
		var l identity.AuditLog
		var actor, target uuidNull
		var before, after, ip, reqID, trace sql.NullString
		if err := rows.Scan(&l.ID, &actor, &l.Action, &l.TargetType, &target, &before, &after,
			&ip, &reqID, &trace, &l.CreatedAt); err != nil {
			return nil, err
		}
		if actor.Valid {
			l.ActorUserID = &actor.UUID
		}
		if target.Valid {
			l.TargetID = &target.UUID
		}
		if before.Valid {
			l.BeforeJSON = &before.String
		}
		if after.Valid {
			l.AfterJSON = &after.String
		}
		if ip.Valid {
			l.IPAddress = &ip.String
		}
		if reqID.Valid {
			l.RequestID = &reqID.String
		}
		if trace.Valid {
			l.TraceID = &trace.String
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

var _ identity.AuditLogRepository = (*AuditLogRepo)(nil)

// --- Object-level authorization readers (enforced in service layer) ---

type StudentLinkRepo struct{ db TxQuerier }

func NewStudentLinkRepo(db TxQuerier) *StudentLinkRepo { return &StudentLinkRepo{db: db} }

// StudentExistsForParent — parent→student link check per AGENTS.md:
// "parent→linked students only ... enforced in service layer not UI".
func (r *StudentLinkRepo) StudentExistsForParent(ctx context.Context, studentID, parentUserID uuid.UUID) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `
		SELECT 1 FROM parent_student_links
		WHERE student_profile_id = $1 AND parent_user_id = $2 LIMIT 1`, studentID, parentUserID).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("check parent student link: %w", err)
	}
	return true, nil
}

// StudentBookingAccess — one round trip that resolves self-ownership, minor
// facts and guardian links for a student profile relative to the actor
// (Phase 3 self-enrollment + <17 gating).
func (r *StudentLinkRepo) StudentBookingAccess(ctx context.Context, studentID, actorUserID uuid.UUID) (booking.StudentBookingAccess, error) {
	var acc booking.StudentBookingAccess
	var userID *uuid.UUID
	var dob *time.Time
	var consent bool
	err := r.db.QueryRowContext(ctx, `
		SELECT sp.user_id, sp.date_of_birth, sp.guardian_consent,
		       EXISTS(SELECT 1 FROM parent_student_links l WHERE l.student_profile_id = sp.id AND l.parent_user_id = $2),
		       EXISTS(SELECT 1 FROM parent_student_links l WHERE l.student_profile_id = sp.id)
		FROM student_profiles sp WHERE sp.id = $1`, studentID, actorUserID).
		Scan(&userID, &dob, &consent, &acc.ParentLinked, &acc.HasLinkedParent)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return acc, nil // unknown profile → no access
		}
		return acc, fmt.Errorf("student booking access: %w", err)
	}
	acc.SelfOwned = userID != nil && *userID == actorUserID
	acc.DateOfBirth = dob
	acc.GuardianConsent = consent
	return acc, nil
}

var _ booking.StudentProfileReader = (*StudentLinkRepo)(nil)

type TutorSubjectCheckRepo struct{ db TxQuerier }

func NewTutorSubjectCheckRepo(db TxQuerier) *TutorSubjectCheckRepo {
	return &TutorSubjectCheckRepo{db: db}
}

// TutorCanTeach — an approved tutor must have an approved tutor_subject row
// for the subject before a private booking can be created.
func (r *TutorSubjectCheckRepo) TutorCanTeach(ctx context.Context, tutorProfileID, subjectID uuid.UUID) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `
		SELECT 1 FROM tutor_subjects
		WHERE tutor_profile_id = $1 AND subject_id = $2 AND is_approved = TRUE LIMIT 1`,
		tutorProfileID, subjectID).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("check tutor subject: %w", err)
	}
	return true, nil
}

func (r *TutorSubjectCheckRepo) SessionRate(ctx context.Context, tutorProfileID uuid.UUID) (float64, string, error) {
	var rate sql.NullFloat64
	var currency sql.NullString
	err := r.db.QueryRowContext(ctx, `
		SELECT hourly_rate_min, currency FROM tutor_profiles WHERE id = $1`, tutorProfileID).
		Scan(&rate, &currency)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", fmt.Errorf("%w: tutor profile not found", domain.ErrNotFound)
		}
		return 0, "", fmt.Errorf("tutor session rate: %w", err)
	}
	if !rate.Valid || rate.Float64 <= 0 {
		return 0, "", fmt.Errorf("%w: tutor has no published session rate", domain.ErrInvalidInput)
	}
	cur := "NGN"
	if currency.Valid && currency.String != "" {
		cur = currency.String
	}
	return rate.Float64, cur, nil
}

// Domain error mapping helpers used by postgres repos.
func mapNotFound(err error, msg string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	return fmt.Errorf("%s: %w", msg, err)
}
