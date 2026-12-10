package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/repository"

	"github.com/google/uuid"
)

// PayoutProvider — outbound money movement seam (bank transfer / provider
// payout API). MockPayoutProvider simulates success for dev + tests.
type PayoutProvider interface {
	Transfer(amount float64, currency string, recipientRef string) (providerRef string, err error)
}

type MockPayoutProvider struct{}

func (m MockPayoutProvider) Transfer(amount float64, currency, recipientRef string) (string, error) {
	return fmt.Sprintf("MOCK-%s", uuid.NewString()[:12]), nil
}

// PayoutService — process_weekly_tutor_payouts cron: PENDING → PROCESSING →
// PAID. Idempotent: only PENDING payouts are picked up, and UpdateStatus
// guards transitions (no double payouts).
//
// SECURITY (YK-005): in production the mock provider MUST NOT record fake
// PAID payouts. ProcessPendingPayouts is fail-closed when failClosed is set —
// it refuses to mark anything PAID (leaving payouts PENDING for a real
// provider) rather than silently pretending money moved.
type PayoutService struct {
	uows       repository.UnitOfWorkFactory
	audit      identity.AuditService
	provider   PayoutProvider
	clock      func() time.Time
	failClosed bool
}

func NewPayoutService(uows repository.UnitOfWorkFactory, audit identity.AuditService, clock func() time.Time) *PayoutService {
	return &PayoutService{uows: uows, audit: audit, provider: MockPayoutProvider{}, clock: clock}
}

// SetFailClosed — when true, the service refuses to mark payouts PAID. Use it
// in production until a real payout provider is configured and certified
// (YK-005). Env-tunable at the worker wiring level.
func (s *PayoutService) SetFailClosed(v bool) { s.failClosed = v }

// WithProvider overrides the payout provider (tests / real provider wiring).
func (s *PayoutService) WithProvider(p PayoutProvider) *PayoutService { s.provider = p; return s }

// ProcessPendingPayouts — runs the weekly payout batch. Returns the number of
// payouts successfully paid out.
func (s *PayoutService) ProcessPendingPayouts(ctx context.Context, limit int) (int, error) {
	// YK-005 fail-closed: do not mark anything PAID when the payout path is
	// disabled (production without a certified real provider). Leave payouts
	// PENDING so a later real provider can settle them; never fake success.
	if s.failClosed {
		return 0, fmt.Errorf("%w: payouts disabled in this environment (no certified provider) — refusing to mark fake PAYOUT as PAID", domain.ErrForbidden)
	}
	if limit < 1 {
		limit = 200
	}
	// M4: the old loop ran everything in ONE uncommitted transaction with a
	// blind (non-CAS) status update and called the provider inside it. Two
	// workers could both read the same PENDING row and both transfer; and a
	// failed final commit rolled every payout back to PENDING after the
	// money had already moved (→ paid again next run). Now, per payout:
	//
	//   1. CLAIM   — CAS PENDING→PROCESSING in its own committed transaction
	//                (exactly one claimer wins; the claim is durable).
	//   2. TRANSFER — call the provider with NO transaction open.
	//   3. RECORD  — CAS PROCESSING→PAID (or →FAILED with the reason) in a
	//                second transaction.
	//
	// A crash between 2 and 3 leaves the payout PROCESSING — visibly stuck
	// for an operator to reconcile, never silently re-paid.
	listUow, err := s.uows.Begin(ctx)
	if err != nil {
		return 0, err
	}
	pending, err := listUow.Payouts().ListByStatus(ctx, payment.PayoutPending, limit)
	listUow.Rollback()
	if err != nil {
		return 0, err
	}

	paid := 0
	for _, p := range pending {
		if p.TransferCode != nil {
			// A Paystack transfer is already in flight for this payout
			// (waiting on an OTP or the bank) — never pay it a second way.
			continue
		}
		claimed, err := s.transitionPayout(ctx, p.ID, []payment.PayoutStatus{payment.PayoutPending},
			payment.PayoutProcessing, nil, nil, nil)
		if err != nil || !claimed {
			continue // another worker/admin got it first, or a transient DB error
		}
		ref, terr := s.provider.Transfer(p.Amount, p.Currency, p.TutorProfileID.String())
		if terr != nil {
			// Definitive provider failure: record it. FAILED payouts are
			// retryable from the admin console (Paystack transfer or manual
			// bank confirmation); they are not auto-retried because this
			// provider seam has no idempotency key.
			reason := terr.Error()
			if _, rerr := s.transitionPayout(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing},
				payment.PayoutFailed, nil, nil, &reason); rerr != nil {
				slog.Error("payout: transfer failed and the failure could not be recorded — payout left PROCESSING",
					"payout_id", p.ID, "transfer_error", terr, "error", rerr)
			}
			_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayout, "payout",
				&p.ID, map[string]any{"status": payment.PayoutProcessing}, map[string]any{
					"status": payment.PayoutFailed, "amount": p.Amount, "currency": p.Currency, "reason": reason,
				}, nil, nil)
			continue
		}
		now := s.clock().UTC()
		recorded, rerr := s.transitionPayout(ctx, p.ID, []payment.PayoutStatus{payment.PayoutProcessing},
			payment.PayoutPaid, &ref, &now, nil)
		if rerr != nil || !recorded {
			// Money moved but the books did not update: do NOT revert to
			// PENDING (that would pay twice). Leave PROCESSING and shout.
			slog.Error("CRITICAL: payout transferred but could not be recorded as PAID — manual reconciliation required",
				"payout_id", p.ID, "provider_ref", ref, "error", rerr)
			continue
		}
		_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayout, "payout",
			&p.ID, map[string]any{"status": payment.PayoutPending}, map[string]any{
				"status": payment.PayoutPaid, "amount": p.Amount, "currency": p.Currency, "provider_ref": ref,
			}, nil, nil)
		paid++
	}
	return paid, nil
}

// transitionPayout — one compare-and-set payout transition in its own
// committed transaction.
func (s *PayoutService) transitionPayout(ctx context.Context, id uuid.UUID, from []payment.PayoutStatus,
	to payment.PayoutStatus, providerRef *string, processedAt *time.Time, failureReason *string) (bool, error) {
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer uow.Rollback()
	ok, err := uow.Payouts().TransitionStatus(ctx, id, from, to, providerRef, processedAt, failureReason)
	if err != nil || !ok {
		return false, err
	}
	if err := uow.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// GetPayoutByEscrow — for the tutor dashboard (Phase 8) and admin console.
func (s *PayoutService) GetPayoutByEscrow(ctx context.Context, escrowHoldID uuid.UUID) (*payment.Payout, error) {
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()
	p, err := uow.Payouts().GetByEscrowHoldID(ctx, escrowHoldID)
	if err != nil {
		return nil, err
	}
	return p, nil
}

var _ = domain.ErrNotFound

// ConfirmBankPayout — admin attestation that the bank transfer was executed
// externally (bank app / provider dashboard) for a PENDING payout. Records
// the external reference and marks the payout PAID. This is NOT the mock
// provider path: an admin confirms a real transfer they performed, so it is
// allowed even where auto-processing is fail-closed — every confirmation is
// audited against the acting admin.
func (s *PayoutService) ConfirmBankPayout(ctx context.Context, adminID, payoutID uuid.UUID, providerReference string) (*payment.Payout, error) {
	providerReference = strings.TrimSpace(providerReference)
	if providerReference == "" || len(providerReference) > 255 {
		return nil, fmt.Errorf("%w: provider reference is required (the bank/provider transaction id)", domain.ErrInvalidInput)
	}
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()

	p, err := uow.Payouts().GetByID(ctx, payoutID)
	if err != nil {
		return nil, err
	}
	// FAILED payouts (a bank transfer that failed/reversed — see the transfer
	// webhook handler) are payable again, so they can be confirmed manually
	// too. PROCESSING is excluded: a transfer may still be in flight.
	if p.Status != payment.PayoutPending && p.Status != payment.PayoutFailed {
		return nil, fmt.Errorf("%w: payout %s is %s (only PENDING or FAILED payouts can be confirmed)", domain.ErrConflict, p.ID, p.Status)
	}
	now := s.clock().UTC()
	// Compare-and-set: a concurrent transfer claim / second confirmation
	// cannot also mark (or pay) this payout.
	done, err := uow.Payouts().TransitionStatus(ctx, payoutID,
		[]payment.PayoutStatus{payment.PayoutPending, payment.PayoutFailed},
		payment.PayoutPaid, &providerReference, &now, nil)
	if err != nil {
		return nil, err
	}
	if !done {
		return nil, fmt.Errorf("%w: payout %s was changed concurrently — reload and retry", domain.ErrConflict, p.ID)
	}
	_ = s.audit.LogStateChange(ctx, &adminID, identity.AuditPayout, "payout",
		&payoutID, map[string]any{"status": p.Status}, map[string]any{
			"status": payment.PayoutPaid, "amount": p.Amount, "currency": p.Currency,
			"provider_reference": providerReference, "manual_confirmation": true,
		}, nil, nil)
	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}
	p.Status = payment.PayoutPaid
	p.ProviderReference = &providerReference
	p.ProcessedAt = &now
	return p, nil
}
