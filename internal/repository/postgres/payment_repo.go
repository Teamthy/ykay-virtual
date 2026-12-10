package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/payment"

	"github.com/google/uuid"
)

type PaymentRepo struct{ db TxQuerier }

func NewPaymentRepo(db TxQuerier) *PaymentRepo { return &PaymentRepo{db: db} }

const paymentColumns = `id, order_id, provider, provider_reference, amount, currency, status, paid_at, metadata, created_at, updated_at`

func scanPayment(row interface{ Scan(...any) error }) (*payment.Payment, error) {
	var p payment.Payment
	var ref sql.NullString
	var paidAt sql.NullTime
	var metadata sql.NullString
	if err := row.Scan(
		&p.ID, &p.OrderID, &p.Provider, &ref, &p.Amount, &p.Currency,
		&p.Status, &paidAt, &metadata, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if ref.Valid {
		p.ProviderReference = &ref.String
	}
	if paidAt.Valid {
		p.PaidAt = &paidAt.Time
	}
	if metadata.Valid {
		p.Metadata = &metadata.String
	}
	return &p, nil
}

func (r *PaymentRepo) Create(ctx context.Context, p *payment.Payment) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO payments (order_id, provider, provider_reference, amount, currency, status, metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb) RETURNING id, created_at, updated_at`,
		p.OrderID, p.Provider, p.ProviderReference, p.Amount, p.Currency, p.Status, p.Metadata,
	).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create payment: %w", err)
	}
	return nil
}

func (r *PaymentRepo) GetByID(ctx context.Context, id uuid.UUID) (*payment.Payment, error) {
	row := r.db.QueryRowContext(ctx, "SELECT "+paymentColumns+" FROM payments WHERE id = $1", id)
	p, err := scanPayment(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return p, nil
}

func (r *PaymentRepo) GetByProviderReference(ctx context.Context, provider payment.PaymentProvider, reference string) (*payment.Payment, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT "+paymentColumns+" FROM payments WHERE provider = $1 AND provider_reference = $2", provider, reference)
	p, err := scanPayment(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return p, nil
}

func (r *PaymentRepo) GetByOrderID(ctx context.Context, orderID uuid.UUID) ([]payment.Payment, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+paymentColumns+" FROM payments WHERE order_id = $1 ORDER BY created_at", orderID)
	if err != nil {
		return nil, fmt.Errorf("list payments by order: %w", err)
	}
	defer rows.Close()
	out := []payment.Payment{}
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *PaymentRepo) UpdateStatus(ctx context.Context, id uuid.UUID, status payment.PaymentStatus, paidAt *time.Time) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE payments SET status = $1, paid_at = $2, updated_at = NOW() WHERE id = $3",
		status, paidAt, id)
	if err != nil {
		return fmt.Errorf("update payment status: %w", err)
	}
	return nil
}

var _ payment.PaymentRepository = (*PaymentRepo)(nil)

// --- Webhooks (idempotent, UNIQUE provider_reference) ---

type PaymentWebhookRepo struct{ db TxQuerier }

func NewPaymentWebhookRepo(db TxQuerier) *PaymentWebhookRepo { return &PaymentWebhookRepo{db: db} }

func (r *PaymentWebhookRepo) Create(ctx context.Context, w *payment.PaymentWebhook) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO payment_webhooks (provider, provider_reference, payload, signature_valid)
		VALUES ($1,$2,$3,$4) RETURNING id, created_at`,
		w.Provider, w.ProviderReference, w.Payload, w.SignatureValid,
	).Scan(&w.ID, &w.CreatedAt)
	if err != nil {
		// 23505 = unique_violation on provider_reference → duplicate webhook.
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("create webhook: %w", err)
	}
	return nil
}

func (r *PaymentWebhookRepo) GetByProviderReference(ctx context.Context, provider payment.PaymentProvider, reference string) (*payment.PaymentWebhook, error) {
	var w payment.PaymentWebhook
	var processedAt sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT id, provider, provider_reference, payload, signature_valid, processed, processed_at, created_at
		FROM payment_webhooks WHERE provider = $1 AND provider_reference = $2`, provider, reference).
		Scan(&w.ID, &w.Provider, &w.ProviderReference, &w.Payload, &w.SignatureValid,
			&w.Processed, &processedAt, &w.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	if processedAt.Valid {
		w.ProcessedAt = &processedAt.Time
	}
	return &w, nil
}

func (r *PaymentWebhookRepo) MarkProcessed(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		"UPDATE payment_webhooks SET processed = TRUE, processed_at = NOW() WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("mark webhook processed: %w", err)
	}
	return nil
}

var _ payment.PaymentWebhookRepository = (*PaymentWebhookRepo)(nil)

// --- Escrow ---

type EscrowHoldRepo struct{ db TxQuerier }

func NewEscrowHoldRepo(db TxQuerier) *EscrowHoldRepo { return &EscrowHoldRepo{db: db} }

const escrowColumns = `id, order_id, payment_id, tutor_profile_id, amount, status,
	held_at, release_at, released_at, dispute_reason, created_at, updated_at`

func scanEscrow(row interface{ Scan(...any) error }) (*payment.EscrowHold, error) {
	var h payment.EscrowHold
	var releaseAt, releasedAt sql.NullTime
	var dispute sql.NullString
	if err := row.Scan(
		&h.ID, &h.OrderID, &h.PaymentID, &h.TutorProfileID, &h.Amount, &h.Status,
		&h.HeldAt, &releaseAt, &releasedAt, &dispute, &h.CreatedAt, &h.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if releaseAt.Valid {
		h.ReleaseAt = &releaseAt.Time
	}
	if releasedAt.Valid {
		h.ReleasedAt = &releasedAt.Time
	}
	if dispute.Valid {
		h.DisputeReason = &dispute.String
	}
	return &h, nil
}

func (r *EscrowHoldRepo) Create(ctx context.Context, h *payment.EscrowHold) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO escrow_holds (order_id, payment_id, tutor_profile_id, amount, status, release_at)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, held_at, created_at, updated_at`,
		h.OrderID, h.PaymentID, h.TutorProfileID, h.Amount, h.Status, h.ReleaseAt,
	).Scan(&h.ID, &h.HeldAt, &h.CreatedAt, &h.UpdatedAt)
	if err != nil {
		// uq_escrow_holds_order_id (000080): storage-layer backstop — a
		// second hold for one order is impossible, surfacing as a clean
		// domain error instead of a raw 500.
		if isUniqueViolation(err) {
			return fmt.Errorf("create escrow hold: %w", domain.ErrAlreadyExists)
		}
		return fmt.Errorf("create escrow hold: %w", err)
	}
	return nil
}

func (r *EscrowHoldRepo) GetByID(ctx context.Context, id uuid.UUID) (*payment.EscrowHold, error) {
	row := r.db.QueryRowContext(ctx, "SELECT "+escrowColumns+" FROM escrow_holds WHERE id = $1", id)
	h, err := scanEscrow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return h, nil
}

func (r *EscrowHoldRepo) GetByOrderID(ctx context.Context, orderID uuid.UUID) ([]payment.EscrowHold, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+escrowColumns+" FROM escrow_holds WHERE order_id = $1 ORDER BY created_at", orderID)
	if err != nil {
		return nil, fmt.Errorf("list escrow holds: %w", err)
	}
	defer rows.Close()
	out := []payment.EscrowHold{}
	for rows.Next() {
		h, err := scanEscrow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

func (r *EscrowHoldRepo) UpdateStatus(ctx context.Context, id uuid.UUID, status payment.EscrowStatus, releasedAt *time.Time, disputeReason *string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE escrow_holds SET status = $1, released_at = $2, dispute_reason = $3, updated_at = NOW()
		WHERE id = $4`, status, releasedAt, disputeReason, id)
	if err != nil {
		return fmt.Errorf("update escrow status: %w", err)
	}
	return nil
}

// ReleaseIfHeld — atomic compare-and-set (YK-007). Only a hold still in HELD
// state is transitioned; a concurrent release/refund that already moved it
// leaves it untouched and returns false, so no duplicate payout/credit can be
// created.
func (r *EscrowHoldRepo) ReleaseIfHeld(ctx context.Context, id uuid.UUID, status payment.EscrowStatus, releasedAt *time.Time, disputeReason *string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE escrow_holds SET status = $1, released_at = $2, dispute_reason = $3, updated_at = NOW()
		WHERE id = $4 AND status = 'HELD'`, status, releasedAt, disputeReason, id)
	if err != nil {
		return false, fmt.Errorf("release escrow (CAS): %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("release escrow rows: %w", err)
	}
	return n > 0, nil
}

func (r *EscrowHoldRepo) ListStaleHeld(ctx context.Context, now time.Time, limit int) ([]payment.EscrowHold, error) {
	if limit < 1 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+escrowColumns+` FROM escrow_holds
		WHERE status = 'HELD' AND release_at IS NOT NULL AND release_at < $1
		ORDER BY release_at LIMIT $2`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list stale escrow holds: %w", err)
	}
	defer rows.Close()
	out := []payment.EscrowHold{}
	for rows.Next() {
		h, err := scanEscrow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

func (r *EscrowHoldRepo) ListByTutorProfileID(ctx context.Context, tutorProfileID uuid.UUID, limit int) ([]payment.EscrowHold, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, "SELECT "+escrowColumns+" FROM escrow_holds WHERE tutor_profile_id = $1 ORDER BY created_at DESC LIMIT $2", tutorProfileID, limit)
	if err != nil {
		return nil, fmt.Errorf("list escrow by tutor: %w", err)
	}
	defer rows.Close()
	out := []payment.EscrowHold{}
	for rows.Next() {
		h, err := scanEscrow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

// ListPaidOrderIDsMissingHold — PAID orders holding a COHORT seat whose
// cohort now has a tutor but which have no escrow hold (H1: the hold was
// skipped at settlement because the cohort had no tutor yet). Ordered oldest
// first so a bounded sweep always makes progress.
func (r *EscrowHoldRepo) ListPaidOrderIDsMissingHold(ctx context.Context, cohortID *uuid.UUID, limit int) ([]uuid.UUID, error) {
	if limit < 1 {
		limit = 200
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT o.id
		FROM orders o
		WHERE o.status = 'PAID'
		  AND EXISTS (
		      SELECT 1 FROM order_items i
		      JOIN cohorts c ON c.id = i.reference_id
		      WHERE i.order_id = o.id AND i.item_type = 'COHORT'
		        AND c.tutor_profile_id IS NOT NULL
		        AND ($1::uuid IS NULL OR c.id = $1::uuid))
		  AND NOT EXISTS (SELECT 1 FROM escrow_holds h WHERE h.order_id = o.id)
		ORDER BY o.created_at, o.id
		LIMIT $2`, uuidArgOrNil(cohortID), limit)
	if err != nil {
		return nil, fmt.Errorf("list paid orders missing escrow hold: %w", err)
	}
	defer rows.Close()
	out := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

var _ payment.EscrowHoldRepository = (*EscrowHoldRepo)(nil)

// --- Payouts ---

type PayoutRepo struct{ db TxQuerier }

func NewPayoutRepo(db TxQuerier) *PayoutRepo { return &PayoutRepo{db: db} }

func (r *PayoutRepo) Create(ctx context.Context, p *payment.Payout) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO payouts (tutor_profile_id, escrow_hold_id, amount, currency, status)
		VALUES ($1,$2,$3,$4,$5) RETURNING id, created_at, updated_at`,
		p.TutorProfileID, p.EscrowHoldID, p.Amount, p.Currency, p.Status,
	).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create payout: %w", err)
	}
	return nil
}

// GetByID returns one payout row (admin confirm flow).
func (r *PayoutRepo) GetByID(ctx context.Context, id uuid.UUID) (*payment.Payout, error) {
	var p payment.Payout
	var provider, providerRef sql.NullString
	var processedAt sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT id, tutor_profile_id, escrow_hold_id, amount, currency, status, provider, provider_reference, processed_at, created_at, updated_at, transfer_code, otp_required, failure_reason, transfer_attempts
		FROM payouts WHERE id = $1`, id).
		Scan(&p.ID, &p.TutorProfileID, &p.EscrowHoldID, &p.Amount, &p.Currency, &p.Status,
			&provider, &providerRef, &processedAt, &p.CreatedAt, &p.UpdatedAt, &p.TransferCode, &p.OTPRequired,
			&p.FailureReason, &p.TransferAttempts)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	if provider.Valid {
		p.Provider = &provider.String
	}
	if providerRef.Valid {
		p.ProviderReference = &providerRef.String
	}
	if processedAt.Valid {
		p.ProcessedAt = &processedAt.Time
	}
	return &p, nil
}

func (r *PayoutRepo) GetByEscrowHoldID(ctx context.Context, escrowHoldID uuid.UUID) (*payment.Payout, error) {
	var p payment.Payout
	var provider, providerRef sql.NullString
	var processedAt sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT id, tutor_profile_id, escrow_hold_id, amount, currency, status, provider, provider_reference, processed_at, created_at, updated_at
		FROM payouts WHERE escrow_hold_id = $1`, escrowHoldID).
		Scan(&p.ID, &p.TutorProfileID, &p.EscrowHoldID, &p.Amount, &p.Currency, &p.Status,
			&provider, &providerRef, &processedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	if provider.Valid {
		p.Provider = &provider.String
	}
	if providerRef.Valid {
		p.ProviderReference = &providerRef.String
	}
	if processedAt.Valid {
		p.ProcessedAt = &processedAt.Time
	}
	return &p, nil
}

func (r *PayoutRepo) ListByStatus(ctx context.Context, status payment.PayoutStatus, limit int) ([]payment.Payout, error) {
	if limit < 1 {
		limit = 200
	}
	cols := `id, tutor_profile_id, escrow_hold_id, amount, currency, status, provider, provider_reference, processed_at, created_at, updated_at, transfer_code, otp_required, failure_reason, transfer_attempts`
	var rows *sql.Rows
	var err error
	if status == "" {
		// No filter → list everything (admin payments console).
		rows, err = r.db.QueryContext(ctx, `SELECT `+cols+` FROM payouts ORDER BY created_at DESC LIMIT $1`, limit)
	} else {
		rows, err = r.db.QueryContext(ctx, `SELECT `+cols+` FROM payouts WHERE status = $1 ORDER BY created_at DESC LIMIT $2`, status, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list payouts: %w", err)
	}
	defer rows.Close()
	out := []payment.Payout{}
	for rows.Next() {
		var p payment.Payout
		var provider, providerRef sql.NullString
		var processedAt sql.NullTime
		if err := rows.Scan(&p.ID, &p.TutorProfileID, &p.EscrowHoldID, &p.Amount, &p.Currency,
			&p.Status, &provider, &providerRef, &processedAt, &p.CreatedAt, &p.UpdatedAt,
			&p.TransferCode, &p.OTPRequired, &p.FailureReason, &p.TransferAttempts); err != nil {
			return nil, err
		}
		if provider.Valid {
			p.Provider = &provider.String
		}
		if providerRef.Valid {
			p.ProviderReference = &providerRef.String
		}
		if processedAt.Valid {
			p.ProcessedAt = &processedAt.Time
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *PayoutRepo) SetTransferMeta(ctx context.Context, id uuid.UUID, transferCode *string, otpRequired bool) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE payouts SET transfer_code = $2, otp_required = $3, updated_at = NOW()
		WHERE id = $1`, id, transferCode, otpRequired)
	if err != nil {
		return fmt.Errorf("set payout transfer meta: %w", err)
	}
	return nil
}

func (r *PayoutRepo) UpdateStatus(ctx context.Context, id uuid.UUID, status payment.PayoutStatus, providerRef *string, processedAt *time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE payouts SET status = $1, provider_reference = $2, processed_at = $3, updated_at = NOW()
		WHERE id = $4`, status, providerRef, processedAt, id)
	if err != nil {
		return fmt.Errorf("update payout status: %w", err)
	}
	return nil
}

func (r *PayoutRepo) ListByTutorProfileID(ctx context.Context, tutorProfileID uuid.UUID, limit int) ([]payment.Payout, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tutor_profile_id, escrow_hold_id, amount, currency, status, provider, provider_reference, processed_at, created_at, updated_at
		FROM payouts WHERE tutor_profile_id = $1 ORDER BY created_at DESC LIMIT $2`, tutorProfileID, limit)
	if err != nil {
		return nil, fmt.Errorf("list payouts by tutor: %w", err)
	}
	defer rows.Close()
	out := []payment.Payout{}
	for rows.Next() {
		var p payment.Payout
		var provider, providerRef sql.NullString
		var processedAt sql.NullTime
		if err := rows.Scan(&p.ID, &p.TutorProfileID, &p.EscrowHoldID, &p.Amount, &p.Currency,
			&p.Status, &provider, &providerRef, &processedAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if provider.Valid {
			p.Provider = &provider.String
		}
		if providerRef.Valid {
			p.ProviderReference = &providerRef.String
		}
		if processedAt.Valid {
			p.ProcessedAt = &processedAt.Time
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TransitionStatus — compare-and-set status change (M4). The WHERE clause
// carries the expected current status(es), so exactly one of several
// concurrent actors (two workers, an admin click, a provider webhook) wins;
// everyone else gets false and must not move money or record a result.
func (r *PayoutRepo) TransitionStatus(ctx context.Context, id uuid.UUID, from []payment.PayoutStatus, to payment.PayoutStatus,
	providerRef *string, processedAt *time.Time, failureReason *string) (bool, error) {
	if len(from) == 0 {
		return false, fmt.Errorf("transition payout: no source status given")
	}
	fromCSV := make([]string, 0, len(from))
	for _, f := range from {
		fromCSV = append(fromCSV, string(f))
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE payouts SET status = $2::payout_status,
			provider_reference = COALESCE($3, provider_reference),
			processed_at = COALESCE($4, processed_at),
			failure_reason = $5,
			updated_at = NOW()
		WHERE id = $1 AND status::text = ANY(string_to_array($6, ','))`,
		id, string(to), providerRef, processedAt, failureReason, strings.Join(fromCSV, ","))
	if err != nil {
		return false, fmt.Errorf("transition payout status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("transition payout rows: %w", err)
	}
	return n > 0, nil
}

// BeginTransferAttempt — claims a PENDING/FAILED payout for a bank transfer
// in one atomic statement (the row lock + status predicate make a double
// click / second worker lose). A payout waiting on a finalize OTP is not
// claimable. The attempt counter only advances on the first attempt and on a
// retry after FAILED, so re-submitting an attempt whose outcome is unknown
// reuses the same provider reference (idempotent at the provider).
func (r *PayoutRepo) BeginTransferAttempt(ctx context.Context, id uuid.UUID) (int, bool, error) {
	var attempt int
	err := r.db.QueryRowContext(ctx, `
		UPDATE payouts SET
			transfer_attempts = transfer_attempts +
				CASE WHEN status = 'FAILED' OR transfer_attempts = 0 THEN 1 ELSE 0 END,
			status = 'PROCESSING', transfer_code = NULL, otp_required = FALSE,
			failure_reason = NULL, updated_at = NOW()
		WHERE id = $1 AND status IN ('PENDING','FAILED')
		  AND NOT (otp_required AND transfer_code IS NOT NULL)
		RETURNING transfer_attempts`, id).Scan(&attempt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("begin payout transfer attempt: %w", err)
	}
	return attempt, true, nil
}

// GetByTransferCode — payout lookup for transfer webhooks.
func (r *PayoutRepo) GetByTransferCode(ctx context.Context, transferCode string) (*payment.Payout, error) {
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM payouts WHERE transfer_code = $1 ORDER BY updated_at DESC LIMIT 1`, transferCode).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return r.GetByID(ctx, id)
}

var _ payment.PayoutRepository = (*PayoutRepo)(nil)

// --- Wallets ---

type WalletRepo struct{ db TxQuerier }

func NewWalletRepo(db TxQuerier) *WalletRepo { return &WalletRepo{db: db} }

func (r *WalletRepo) GetByUserID(ctx context.Context, userID uuid.UUID) (*payment.Wallet, error) {
	var w payment.Wallet
	err := r.db.QueryRowContext(ctx, `
		SELECT id, user_id, balance, currency, created_at, updated_at FROM wallets WHERE user_id = $1`, userID).
		Scan(&w.ID, &w.UserID, &w.Balance, &w.Currency, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return &w, nil
}

func (r *WalletRepo) Create(ctx context.Context, w *payment.Wallet) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO wallets (user_id, balance, currency) VALUES ($1,$2,$3)
		RETURNING id, created_at, updated_at`,
		w.UserID, w.Balance, w.Currency).Scan(&w.ID, &w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create wallet: %w", err)
	}
	return nil
}

// GetOrCreate ensures a wallet row exists (called at order creation so every
// paying parent has a wallet; CHECK balance >= 0 guards negative balances).
func (r *WalletRepo) GetOrCreate(ctx context.Context, userID uuid.UUID, currency string) (*payment.Wallet, error) {
	w, err := r.GetByUserID(ctx, userID)
	if err == nil {
		return w, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	w = &payment.Wallet{UserID: userID, Balance: 0, Currency: currency}
	if err := r.Create(ctx, w); err != nil && !isUniqueViolation(err) {
		return nil, err
	}
	return r.GetByUserID(ctx, userID)
}

func (r *WalletRepo) Credit(ctx context.Context, userID uuid.UUID, amount float64) error {
	_, err := r.apply(ctx, userID, amount, "CREDIT", payment.WalletLedgerEntry{RefType: "UNSPECIFIED"})
	return err
}

// CreditEntry — Credit with journal metadata. The whole mutation (row lock →
// idempotency claim → balance update → journal insert) happens inside the
// wallet_apply() SQL function, i.e. one atomic statement: it is transaction-
// safe inside a UoW (rolls back with the caller) and crash-safe when called
// standalone on the pool (no claim-without-balance window).
func (r *WalletRepo) CreditEntry(ctx context.Context, userID uuid.UUID, amount float64, entry payment.WalletLedgerEntry) error {
	if entry.RefType == "" {
		entry.RefType = "UNSPECIFIED"
	}
	_, err := r.apply(ctx, userID, amount, "CREDIT", entry)
	return err
}

func (r *WalletRepo) Debit(ctx context.Context, userID uuid.UUID, amount float64) error {
	_, err := r.apply(ctx, userID, amount, "DEBIT", payment.WalletLedgerEntry{RefType: "UNSPECIFIED"})
	return err
}

// apply — runs the wallet_apply() stored function (migration 000081) and
// maps its declared SQLSTATEs back to domain errors:
//   - no_data_found (P0002)      → domain.ErrNotFound (no wallet)
//   - check_violation (23514)    → domain.ErrInsufficientBalance (debit guard)
//   - idempotent replay          → returns the current balance, no mutation.
func (r *WalletRepo) apply(ctx context.Context, userID uuid.UUID, amount float64,
	direction string, entry payment.WalletLedgerEntry) (float64, error) {

	var key any
	if entry.IdempotencyKey != "" {
		key = entry.IdempotencyKey
	}
	var balance float64
	err := r.db.QueryRowContext(ctx,
		`SELECT wallet_apply($1, $2, $3, $4, $5, $6)`,
		userID, amount, direction, entry.RefType, uuidArgOrNil(entry.RefID), key,
	).Scan(&balance)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// wallet_apply always returns a row or raises — defensive only.
			return 0, domain.ErrNotFound
		}
		switch sqlStateCode(err) {
		case "P0002":
			return 0, domain.ErrNotFound
		case "23514":
			return 0, domain.ErrInsufficientBalance
		}
		return 0, fmt.Errorf("wallet %s: %w", direction, err)
	}
	return balance, nil
}

// uuidArgOrNil — a nil *uuid.UUID becomes a SQL NULL parameter (passing the
// typed nil directly would go down the driver.Valuer path on a nil pointer).
func uuidArgOrNil(p *uuid.UUID) any {
	if p == nil {
		return nil
	}
	return *p
}

// sqlStateCode — extracts the SQLSTATE across both driver error shapes
// (lib/pq's *pq.Error exposes SQLState(); pgx-style errors expose Code()).
// Returns "" when the error carries no SQLSTATE.
func sqlStateCode(err error) string {
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		return pgErr.Code()
	}
	var sqlState interface{ SQLState() string }
	if errors.As(err, &sqlState) {
		return sqlState.SQLState()
	}
	return ""
}

var _ payment.WalletRepository = (*WalletRepo)(nil)

// isUniqueViolation — recognizes Postgres 23505 (unique_violation) across
// both driver shapes: pgx-style errors with a Code() method AND lib/pq
// errors with a SQLState() method (latent bug: lib/pq's *pq.Error only has
// SQLState, so duplicate webhooks/orders used to surface as raw 500s).
func isUniqueViolation(err error) bool {
	var code string
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		code = pgErr.Code()
	} else {
		var sqlState interface{ SQLState() string }
		if errors.As(err, &sqlState) {
			code = sqlState.SQLState()
		}
	}
	return code == "23505"
}

// isForeignKeyViolation — recognizes Postgres 23503 (foreign_key_violation)
// across both pgx (Code()) and lib/pq (SQLState()) driver error shapes.
func isForeignKeyViolation(err error) bool {
	var code string
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		code = pgErr.Code()
	} else {
		var sqlState interface{ SQLState() string }
		if errors.As(err, &sqlState) {
			code = sqlState.SQLState()
		}
	}
	return code == "23503"
}
