package payment

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

type OrderStatus string

const (
	OrderPending   OrderStatus = "PENDING"
	OrderPaid      OrderStatus = "PAID"
	OrderFailed    OrderStatus = "FAILED"
	OrderRefunded  OrderStatus = "REFUNDED"
	OrderCancelled OrderStatus = "CANCELLED"
)

type PaymentStatus string

const (
	PaymentPending  PaymentStatus = "PENDING"
	PaymentSuccess  PaymentStatus = "SUCCESS"
	PaymentFailed   PaymentStatus = "FAILED"
	PaymentRefunded PaymentStatus = "REFUNDED"
)

type PaymentProvider string

const (
	ProviderPaystack     PaymentProvider = "PAYSTACK"
	ProviderFlutterwave  PaymentProvider = "FLUTTERWAVE"
	ProviderStripe       PaymentProvider = "STRIPE"
	ProviderManual       PaymentProvider = "MANUAL"
	ProviderBankTransfer PaymentProvider = "BANK_TRANSFER"
)

type EscrowStatus string

const (
	EscrowHeld     EscrowStatus = "HELD"
	EscrowReleased EscrowStatus = "RELEASED"
	EscrowRefunded EscrowStatus = "REFUNDED"
	EscrowDisputed EscrowStatus = "DISPUTED"
)

type PayoutStatus string

const (
	PayoutPending    PayoutStatus = "PENDING"
	PayoutProcessing PayoutStatus = "PROCESSING"
	PayoutPaid       PayoutStatus = "PAID"
	PayoutFailed     PayoutStatus = "FAILED"
)

type Wallet struct {
	ID        uuid.UUID `json:"id"`
	UserID    uuid.UUID `json:"user_id"`
	Balance   float64   `json:"balance"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WalletTransaction — append-only journal entry for every wallet mutation.
// Balance changes are never anonymous: each row records what happened
// (direction/amount), where it landed (balance_after), why (ref_type/ref_id)
// and is replay-safe via a unique idempotency_key. Reconciliation invariant:
// for every wallet, balance == SUM(credits) − SUM(debits).
type WalletTransaction struct {
	ID             uuid.UUID  `json:"id"`
	WalletID       uuid.UUID  `json:"wallet_id"`
	UserID         uuid.UUID  `json:"user_id"`
	Direction      string     `json:"direction"` // CREDIT | DEBIT
	Amount         float64    `json:"amount"`
	BalanceAfter   float64    `json:"balance_after"`
	RefType        string     `json:"ref_type"`
	RefID          *uuid.UUID `json:"ref_id,omitempty"`
	IdempotencyKey *string    `json:"idempotency_key,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

type Order struct {
	ID             uuid.UUID   `json:"id"`
	OrderNumber    string      `json:"order_number"`
	ParentUserID   uuid.UUID   `json:"parent_user_id"`
	StudentID      *uuid.UUID  `json:"student_profile_id,omitempty"`
	InstitutionID  *uuid.UUID  `json:"institution_id,omitempty"`
	Status         OrderStatus `json:"status"`
	Subtotal       float64     `json:"subtotal"`
	DiscountAmount float64     `json:"discount_amount"`
	TotalAmount    float64     `json:"total_amount"`
	Currency       string      `json:"currency"`
	IdempotencyKey *string     `json:"idempotency_key,omitempty"`
	CreatedAt      time.Time   `json:"created_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
}

type OrderItem struct {
	ID          uuid.UUID `json:"id"`
	OrderID     uuid.UUID `json:"order_id"`
	ItemType    string    `json:"item_type"`
	ReferenceID uuid.UUID `json:"reference_id"`
	Description *string   `json:"description,omitempty"`
	Quantity    int       `json:"quantity"`
	UnitPrice   float64   `json:"unit_price"`
	TotalPrice  float64   `json:"total_price"`
	CreatedAt   time.Time `json:"created_at"`
}

type Payment struct {
	ID                uuid.UUID       `json:"id"`
	OrderID           uuid.UUID       `json:"order_id"`
	Provider          PaymentProvider `json:"provider"`
	ProviderReference *string         `json:"provider_reference,omitempty"`
	Amount            float64         `json:"amount"`
	Currency          string          `json:"currency"`
	Status            PaymentStatus   `json:"status"`
	PaidAt            *time.Time      `json:"paid_at,omitempty"`
	Metadata          *string         `json:"metadata,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type PaymentWebhook struct {
	ID                uuid.UUID       `json:"id"`
	Provider          PaymentProvider `json:"provider"`
	ProviderReference string          `json:"provider_reference"`
	Payload           string          `json:"payload"`
	SignatureValid    bool            `json:"signature_valid"`
	Processed         bool            `json:"processed"`
	ProcessedAt       *time.Time      `json:"processed_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
}

type EscrowHold struct {
	ID             uuid.UUID    `json:"id"`
	OrderID        uuid.UUID    `json:"order_id"`
	PaymentID      uuid.UUID    `json:"payment_id"`
	TutorProfileID uuid.UUID    `json:"tutor_profile_id"`
	Amount         float64      `json:"amount"`
	Status         EscrowStatus `json:"status"`
	HeldAt         time.Time    `json:"held_at"`
	ReleaseAt      *time.Time   `json:"release_at,omitempty"`
	ReleasedAt     *time.Time   `json:"released_at,omitempty"`
	DisputeReason  *string      `json:"dispute_reason,omitempty"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

type Payout struct {
	ID                uuid.UUID    `json:"id"`
	TutorProfileID    uuid.UUID    `json:"tutor_profile_id"`
	EscrowHoldID      uuid.UUID    `json:"escrow_hold_id"`
	Amount            float64      `json:"amount"`
	Currency          string       `json:"currency"`
	Status            PayoutStatus `json:"status"`
	Provider          *string      `json:"provider,omitempty"`
	ProviderReference *string      `json:"provider_reference,omitempty"`
	ProcessedAt       *time.Time   `json:"processed_at,omitempty"`
	// TransferCode — Paystack transfer_code once initiated (000056).
	TransferCode *string `json:"transfer_code,omitempty"`
	// OTPRequired — Paystack asked for an OTP to finalize the transfer.
	OTPRequired bool `json:"otp_required"`
	// FailureReason — why the last transfer attempt failed/reversed (000083).
	FailureReason *string `json:"failure_reason,omitempty"`
	// TransferAttempts — number of bank-transfer attempts started (000083).
	// Each retry after a FAILED attempt needs a fresh provider reference.
	TransferAttempts int       `json:"transfer_attempts"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type PaymentProviderInterface interface {
	VerifyWebhookSignature(payload []byte, signature string) bool
	CreatePaymentLink(amount float64, currency, reference, email string) (string, error)
}

// TransferReference — the idempotency reference sent to the transfer
// provider for the given attempt. Attempt 1 uses the bare payout id (the
// historical format, so in-flight transfers keep matching their webhooks);
// a retry after a FAILED attempt appends "-rN" because providers reject a
// reference they have already seen.
func (p *Payout) TransferReference(attempt int) string {
	if attempt <= 1 {
		return p.ID.String()
	}
	return fmt.Sprintf("%s-r%d", p.ID, attempt)
}

// ParseTransferReference splits a provider transfer reference back into the
// payout id and attempt number. ok=false when it is not one of ours.
func ParseTransferReference(ref string) (id uuid.UUID, attempt int, ok bool) {
	attempt = 1
	base := ref
	if len(ref) > 36 {
		var n int
		if _, err := fmt.Sscanf(ref[36:], "-r%d", &n); err != nil || n < 2 {
			return uuid.Nil, 0, false
		}
		base, attempt = ref[:36], n
	}
	id, err := uuid.Parse(base)
	if err != nil {
		return uuid.Nil, 0, false
	}
	return id, attempt, true
}
