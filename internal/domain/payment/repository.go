package payment

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Repository interfaces for orders, payments, escrow and payouts.
// Money mutations MUST run inside DB transactions (service layer) — these
// interfaces are transaction-agnostic; the postgres implementation exposes
// WithTx to the service via internal/repository/postgres.Postgres.

type OrderRepository interface {
	Create(ctx context.Context, o *Order) error
	CreateItem(ctx context.Context, item *OrderItem) error
	GetByID(ctx context.Context, id uuid.UUID) (*Order, error)
	GetByIDempotencyKey(ctx context.Context, key string) (*Order, error)
	GetByNumber(ctx context.Context, number string) (*Order, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, status OrderStatus) error
	// TryMarkPaid — atomic settle transition: PENDING or CANCELLED → PAID.
	// CANCELLED is included deliberately: the checkout-abandon sweep cancels
	// stale PENDING orders, and a late-but-real gateway capture must revive
	// them (the designed "late webhook after expiry" flow). Returns true only
	// for the single caller that wins the transition; every concurrent
	// settler (webhook / verify / manual confirm) observes false and must
	// treat the settlement as a duplicate. PAID and REFUNDED are never
	// settleable — this is the exactly-once arbiter for order settlement.
	TryMarkPaid(ctx context.Context, id uuid.UUID) (bool, error)
	// CancelIfPending — atomic PENDING→CANCELLED compare-and-set for the
	// checkout-abandon sweep: the cancellation only applies if the payment
	// webhook has not settled the order first (returns false when it has), so
	// a PAID order can never be overwritten to CANCELLED by the cron.
	CancelIfPending(ctx context.Context, id uuid.UUID) (bool, error)
	Update(ctx context.Context, o *Order) error
	ListItems(ctx context.Context, orderID uuid.UUID) ([]OrderItem, error)
	// ListItemsByOrderIDs batch-loads items for many orders in one query
	// (parent dashboard — no N+1). Empty ids returns an empty map.
	ListItemsByOrderIDs(ctx context.Context, orderIDs []uuid.UUID) (map[uuid.UUID][]OrderItem, error)
	ListByParentUserID(ctx context.Context, parentUserID uuid.UUID, limit, offset int) ([]Order, int64, error)
	// ListAll — admin payments view (phase 38).
	ListAll(ctx context.Context, limit, offset int) ([]Order, int64, error)
}

type PaymentRepository interface {
	Create(ctx context.Context, p *Payment) error
	GetByID(ctx context.Context, id uuid.UUID) (*Payment, error)
	GetByProviderReference(ctx context.Context, provider PaymentProvider, reference string) (*Payment, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, status PaymentStatus, paidAt *time.Time) error
	GetByOrderID(ctx context.Context, orderID uuid.UUID) ([]Payment, error)
}

type PaymentWebhookRepository interface {
	// Create is idempotent: the underlying unique constraint on
	// provider_reference means a concurrent duplicate insert returns
	// ErrAlreadyExists — the service treats that as "already processed".
	Create(ctx context.Context, w *PaymentWebhook) error
	GetByProviderReference(ctx context.Context, provider PaymentProvider, reference string) (*PaymentWebhook, error)
	MarkProcessed(ctx context.Context, id uuid.UUID) error
}

type EscrowHoldRepository interface {
	Create(ctx context.Context, h *EscrowHold) error
	GetByID(ctx context.Context, id uuid.UUID) (*EscrowHold, error)
	GetByOrderID(ctx context.Context, orderID uuid.UUID) ([]EscrowHold, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, status EscrowStatus, releasedAt *time.Time, disputeReason *string) error
	// ReleaseIfHeld — atomic compare-and-set: transitions an escrow hold from
	// HELD to the target status ONLY if it is still HELD. Returns true when it
	// performed the transition, false when the hold was already in another
	// state (concurrent release/refund won the race). This is the guarded
	// transition that prevents double settlement (YK-007).
	ReleaseIfHeld(ctx context.Context, id uuid.UUID, status EscrowStatus, releasedAt *time.Time, disputeReason *string) (bool, error)
	// ListStaleHeld lists HELD holds whose release_at has passed — used by the
	// expire_stale_booking_holds cron (Tuteria parity: 3-day auto release).
	ListStaleHeld(ctx context.Context, now time.Time, limit int) ([]EscrowHold, error)
	ListByTutorProfileID(ctx context.Context, tutorProfileID uuid.UUID, limit int) ([]EscrowHold, error)
	// ListPaidOrderIDsMissingHold — PAID orders that bought a COHORT seat but
	// have no escrow hold (the cohort had no tutor when the payment settled,
	// so there was nobody to hold the money for). Feeds the escrow backfill
	// that runs when a tutor is assigned and from the worker sweep. A nil
	// cohortID scans every cohort that now has a tutor. Oldest orders first.
	ListPaidOrderIDsMissingHold(ctx context.Context, cohortID *uuid.UUID, limit int) ([]uuid.UUID, error)
}

type PayoutRepository interface {
	Create(ctx context.Context, p *Payout) error
	GetByID(ctx context.Context, id uuid.UUID) (*Payout, error)
	GetByEscrowHoldID(ctx context.Context, escrowHoldID uuid.UUID) (*Payout, error)
	ListByStatus(ctx context.Context, status PayoutStatus, limit int) ([]Payout, error)
	ListByTutorProfileID(ctx context.Context, tutorProfileID uuid.UUID, limit int) ([]Payout, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, status PayoutStatus, providerRef *string, processedAt *time.Time) error
	// SetTransferMeta records (or clears, with nil transferCode) the Paystack
	// transfer_code + OTP flag on a payout (initiate/finalize flow).
	SetTransferMeta(ctx context.Context, id uuid.UUID, transferCode *string, otpRequired bool) error
	// TransitionStatus — atomic compare-and-set: moves the payout to `to`
	// ONLY when its current status is one of `from`. Returns false when a
	// concurrent actor (second worker, admin click, provider webhook) already
	// moved it — the caller must then NOT move money / record a result.
	// providerRef and processedAt overwrite the stored values only when
	// non-nil; failureReason is always stored (nil clears it).
	TransitionStatus(ctx context.Context, id uuid.UUID, from []PayoutStatus, to PayoutStatus,
		providerRef *string, processedAt *time.Time, failureReason *string) (bool, error)
	// BeginTransferAttempt — claims a PENDING or FAILED payout for a bank
	// transfer: status → PROCESSING, previous transfer code / OTP flag /
	// failure reason cleared, and the attempt counter bumped when this is the
	// first attempt or a retry after a FAILED one. Returns the attempt number
	// (see Payout.TransferReference) and ok=false when the payout is not
	// claimable (already PROCESSING/PAID, or waiting on a finalize OTP).
	BeginTransferAttempt(ctx context.Context, id uuid.UUID) (attempt int, ok bool, err error)
	// GetByTransferCode — lookup for provider transfer webhooks that carry
	// only the provider's transfer code.
	GetByTransferCode(ctx context.Context, transferCode string) (*Payout, error)
}

// WalletLedgerEntry — journal metadata attached to a wallet mutation.
// RefType/RefID answer "why did this balance change?" (e.g.
// REFERRAL_REWARD, ESCROW_REFUND); IdempotencyKey makes the whole mutation
// (journal row + balance change) apply at most once across any number of
// retries, processes or replayed webhooks.
type WalletLedgerEntry struct {
	RefType        string     // e.g. "REFERRAL_REWARD", "ESCROW_REFUND"
	RefID          *uuid.UUID // domain object responsible for the mutation
	IdempotencyKey string     // unique across the ledger; empty = not keyed
}

type WalletRepository interface {
	GetByUserID(ctx context.Context, userID uuid.UUID) (*Wallet, error)
	Create(ctx context.Context, w *Wallet) error
	// GetOrCreate ensures a wallet row exists for the user (created on first
	// order so every paying parent has a wallet).
	GetOrCreate(ctx context.Context, userID uuid.UUID, currency string) (*Wallet, error)
	// Credit/Debit mutate balance atomically and write an append-only
	// wallet_transactions journal row in the same atomic step (no balance
	// change without a ledger record).
	Credit(ctx context.Context, userID uuid.UUID, amount float64) error
	Debit(ctx context.Context, userID uuid.UUID, amount float64) error
	// CreditEntry — Credit with journal metadata. When entry.IdempotencyKey
	// is non-empty the mutation is applied at most once: a replayed call
	// (crash-retry, duplicate webhook, concurrent qualifier) is a no-op.
	CreditEntry(ctx context.Context, userID uuid.UUID, amount float64, entry WalletLedgerEntry) error
}

// CouponRepository — coupon/discount engine (gap #6).
type CouponRepository interface {
	Create(ctx context.Context, c *Coupon) error
	GetByCode(ctx context.Context, code string) (*Coupon, error)
	GetByID(ctx context.Context, id uuid.UUID) (*Coupon, error)
	List(ctx context.Context, page, pageSize int) ([]Coupon, int64, error)
	Update(ctx context.Context, c *Coupon) error
	IncrementUsage(ctx context.Context, id uuid.UUID, by int) error
	// ClaimUsage — atomic, limit-checked usage increment:
	//   UPDATE coupons SET used_count = used_count + 1
	//   WHERE id = $1 AND (usage_limit = 0 OR used_count < usage_limit)
	// Returns false when the coupon is exhausted. In Postgres the UPDATE
	// also row-locks the coupon until the surrounding transaction ends, so
	// every concurrent redeemer of the same coupon is serialized behind it
	// (the per-user limit is checked under that lock).
	ClaimUsage(ctx context.Context, id uuid.UUID) (bool, error)
	// ReleaseByOrder — gives back the redemption(s) recorded for an order
	// that was cancelled/expired/refunded: marks them released and
	// decrements used_count (floored at 0). Idempotent; returns how many
	// redemptions were released.
	ReleaseByOrder(ctx context.Context, orderID uuid.UUID) (int, error)
	// ReclaimByOrder — inverse of ReleaseByOrder for a cancelled order that
	// is revived by a late payment: the discount was really used, so the
	// redemption counts again. Idempotent.
	ReclaimByOrder(ctx context.Context, orderID uuid.UUID) (int, error)
	// OrderCurrency — currency of the order a redemption is being recorded
	// for (FIXED coupons are only valid in their own currency).
	OrderCurrency(ctx context.Context, orderID uuid.UUID) (string, error)
	// CountUserRedemptions returns how many times a user has used a coupon.
	CountUserRedemptions(ctx context.Context, couponID, userID uuid.UUID) (int, error)
	// RecordRedemption stores one redemption linked to an order.
	RecordRedemption(ctx context.Context, couponID, userID, orderID uuid.UUID, discount float64) error
}
