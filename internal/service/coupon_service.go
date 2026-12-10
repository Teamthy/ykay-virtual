package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/payment"

	"github.com/google/uuid"
)

// CouponService — validates and applies promotional discounts (gap #6).
type CouponService struct {
	repo payment.CouponRepository
	now  func() time.Time
}

func NewCouponService(repo payment.CouponRepository) *CouponService {
	return &CouponService{repo: repo, now: time.Now}
}

// Validate checks a coupon code is usable for a subtotal and returns the coupon
// plus the discount it would apply (no usage is recorded).
func (s *CouponService) Validate(ctx context.Context, code, userID string, subtotal float64) (*payment.Coupon, float64, error) {
	coupon, err := s.validateWithRepo(ctx, s.repo, code, userID, subtotal)
	if err != nil {
		return nil, 0, err
	}
	return coupon, coupon.Calculate(subtotal), nil
}

// ValidateWithRepo validates a coupon against a transaction-scoped repo (used
// inside the booking UoW). No usage is recorded.
func (s *CouponService) ValidateWithRepo(ctx context.Context, repo payment.CouponRepository, code, userID string, subtotal float64) (*payment.Coupon, float64, error) {
	coupon, err := s.validateWithRepo(ctx, repo, code, userID, subtotal)
	if err != nil {
		return nil, 0, err
	}
	return coupon, coupon.Calculate(subtotal), nil
}

// Record records a redemption inside the order transaction (M5).
//
// The old flow was check-then-increment: Validate read used_count, and Record
// blindly did used_count+1, so N concurrent checkouts could all pass the
// check and over-redeem a limited coupon (and one user could beat the
// per-user limit with parallel requests). Now:
//
//  1. ClaimUsage is ONE guarded UPDATE (… WHERE used_count < usage_limit).
//     Zero rows ⇒ the coupon is exhausted. In Postgres the UPDATE row-locks
//     the coupon until the order transaction ends, so every other redeemer
//     of the same coupon queues behind this transaction.
//  2. The per-user limit is counted AFTER the claim, i.e. under that lock —
//     a parallel request by the same user can only count once we committed.
//  3. FIXED coupons are only valid for orders in the coupon's currency (a
//     "5000 off" NGN coupon must never take 5000 off a USD order).
//
// Any failure returns an error so the caller's transaction rolls back; the
// claim is also undone explicitly for the non-transactional memory store.
func (s *CouponService) Record(ctx context.Context, repo payment.CouponRepository, couponID, userID, orderID uuid.UUID, discount float64) error {
	claimed, err := repo.ClaimUsage(ctx, couponID)
	if err != nil {
		return err
	}
	if !claimed {
		return fmt.Errorf("%w: coupon has reached its usage limit", domain.ErrConflict)
	}
	undo := func(cause error) error {
		// No-op in Postgres terms (the tx rolls back); required for memory.
		_ = repo.IncrementUsage(ctx, couponID, -1)
		return cause
	}
	coupon, err := repo.GetByID(ctx, couponID)
	if err != nil {
		return undo(err)
	}
	if coupon.PerUserLimit > 0 {
		n, cerr := repo.CountUserRedemptions(ctx, couponID, userID)
		if cerr != nil {
			return undo(cerr)
		}
		if n >= coupon.PerUserLimit {
			return undo(fmt.Errorf("%w: you have already used this coupon", domain.ErrConflict))
		}
	}
	if coupon.DiscountType == payment.CouponFixed {
		cur, oerr := repo.OrderCurrency(ctx, orderID)
		if oerr != nil && !errors.Is(oerr, domain.ErrNotFound) {
			return undo(oerr)
		}
		if oerr == nil && !strings.EqualFold(strings.TrimSpace(cur), strings.TrimSpace(coupon.Currency)) {
			return undo(fmt.Errorf("%w: coupon %s is a fixed %s discount and cannot be used on a %s order",
				domain.ErrInvalidInput, coupon.Code, coupon.Currency, cur))
		}
	}
	if err := repo.RecordRedemption(ctx, couponID, userID, orderID, discount); err != nil {
		return undo(err)
	}
	return nil
}

// ReleaseCouponForOrder — gives back the coupon use recorded for an order
// that will never be paid (checkout expired/cancelled) or was refunded, so
// abandoned checkouts do not permanently burn a limited coupon. Runs inside
// the caller's unit of work; idempotent (released rows are not matched twice).
func ReleaseCouponForOrder(ctx context.Context, repo payment.CouponRepository, orderID uuid.UUID) error {
	if repo == nil {
		return nil
	}
	_, err := repo.ReleaseByOrder(ctx, orderID)
	return err
}

// Apply validates a coupon and, if valid, records a redemption + increments
// usage. Call inside the order's transaction before commit.
func (s *CouponService) Apply(ctx context.Context, code, userID string, orderID uuid.UUID, subtotal float64) (*payment.Coupon, float64, error) {
	return s.ApplyWithRepo(ctx, s.repo, code, userID, orderID, subtotal)
}

// ApplyWithRepo is Apply against a transaction-scoped repo.
func (s *CouponService) ApplyWithRepo(ctx context.Context, repo payment.CouponRepository, code, userID string, orderID uuid.UUID, subtotal float64) (*payment.Coupon, float64, error) {
	coupon, err := s.validateWithRepo(ctx, repo, code, userID, subtotal)
	if err != nil {
		return nil, 0, err
	}
	discount := coupon.Calculate(subtotal)
	uid, perr := uuid.Parse(userID)
	if perr != nil {
		return nil, 0, fmt.Errorf("%w: invalid user id", domain.ErrInvalidInput)
	}
	// Same atomic claim + per-user + currency guards as the checkout path.
	if err := s.Record(ctx, repo, coupon.ID, uid, orderID, discount); err != nil {
		return nil, 0, err
	}
	return coupon, discount, nil
}

func (s *CouponService) validateWithRepo(ctx context.Context, repo payment.CouponRepository, code, userID string, subtotal float64) (*payment.Coupon, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return nil, fmt.Errorf("%w: coupon code is required", domain.ErrInvalidInput)
	}
	coupon, err := repo.GetByCode(ctx, code)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, fmt.Errorf("%w: coupon not found", domain.ErrInvalidInput)
		}
		return nil, err
	}
	if err := coupon.Validate(s.now().UTC(), subtotal); err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrInvalidInput, err.Error())
	}
	// Per-user limit.
	if coupon.PerUserLimit > 0 {
		if userID != "" {
			uid, perr := uuid.Parse(userID)
			if perr == nil {
				n, cerr := repo.CountUserRedemptions(ctx, coupon.ID, uid)
				if cerr != nil {
					return nil, cerr
				}
				if n >= coupon.PerUserLimit {
					return nil, fmt.Errorf("%w: you have already used this coupon", domain.ErrConflict)
				}
			}
		}
	}
	return coupon, nil
}

// CreateCouponInput — admin coupon definition.
type CreateCouponInput struct {
	Code              string
	Description       *string
	DiscountType      payment.CouponDiscountType
	DiscountValue     float64
	Currency          string
	MinOrderAmount    float64
	MaxDiscountAmount *float64
	UsageLimit        int
	PerUserLimit      int
	ValidFrom         *time.Time
	ValidUntil        *time.Time
}

// CreateCoupon — admin creates a coupon.
func (s *CouponService) CreateCoupon(ctx context.Context, adminID uuid.UUID, in CreateCouponInput) (*payment.Coupon, error) {
	code := strings.ToUpper(strings.TrimSpace(in.Code))
	if code == "" {
		return nil, fmt.Errorf("%w: coupon code is required", domain.ErrInvalidInput)
	}
	if in.DiscountType != payment.CouponPercent && in.DiscountType != payment.CouponFixed {
		return nil, fmt.Errorf("%w: discount_type must be PERCENT or FIXED", domain.ErrInvalidInput)
	}
	if in.DiscountValue < 0 || (in.DiscountType == payment.CouponPercent && in.DiscountValue > 100) {
		return nil, fmt.Errorf("%w: invalid discount_value", domain.ErrInvalidInput)
	}
	if in.Currency == "" {
		in.Currency = "NGN"
	}
	coupon := &payment.Coupon{
		Code:              code,
		Description:       in.Description,
		DiscountType:      in.DiscountType,
		DiscountValue:     in.DiscountValue,
		Currency:          in.Currency,
		MinOrderAmount:    in.MinOrderAmount,
		MaxDiscountAmount: in.MaxDiscountAmount,
		UsageLimit:        in.UsageLimit,
		PerUserLimit:      in.PerUserLimit,
		ValidFrom:         in.ValidFrom,
		ValidUntil:        in.ValidUntil,
		IsActive:          true,
		CreatedBy:         &adminID,
	}
	if err := s.repo.Create(ctx, coupon); err != nil {
		return nil, err
	}
	return coupon, nil
}

// ListCoupons — admin coupon listing.
func (s *CouponService) ListCoupons(ctx context.Context, page, pageSize int) ([]payment.Coupon, int64, error) {
	if s.repo == nil {
		return []payment.Coupon{}, 0, nil
	}
	return s.repo.List(ctx, page, pageSize)
}

// SetCouponActive — admin pauses or resumes a coupon. Pausing takes effect on
// the next validation; orders already placed with the code keep their price.
func (s *CouponService) SetCouponActive(ctx context.Context, id uuid.UUID, active bool) (*payment.Coupon, error) {
	if s.repo == nil {
		return nil, domain.ErrNotFound
	}
	c, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.IsActive == active {
		return c, nil
	}
	c.IsActive = active
	if err := s.repo.Update(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}
