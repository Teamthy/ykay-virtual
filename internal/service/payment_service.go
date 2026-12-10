package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/booking"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/domain/plus"
	"ykay-virtual/internal/notification"
	payment_provider "ykay-virtual/internal/payment"
	"ykay-virtual/internal/repository"

	"github.com/google/uuid"
)

// PaymentService — money engine: payment initiation, idempotent signature-
// verified webhooks, escrow hold/release/refund, and the payout crons.
//
// Invariants (per AGENTS.md / PRD):
//   - Webhooks are verified server-side; the client redirect is never trusted.
//   - payment_webhooks.provider_reference UNIQUE ⇒ duplicate webhook delivery
//     can never double-charge (SLO: zero duplicate charges).
//   - All money mutations run inside one UnitOfWork + audit log.

type PaymentService struct {
	uows       repository.UnitOfWorkFactory
	providers  map[payment.PaymentProvider]payment_provider.Provider
	audit      identity.AuditService
	escrowRead payment.EscrowHoldRepository // plain (non-tx) reader for cron scans
	HoldPeriod time.Duration                // default escrow hold before auto-release (Tuteria: 72h)
	Clock      func() time.Time
	PayoutSvc  *PayoutService
	referrals  ReferralQualifier
	// refundsEnabled — YK-006 fail-closed. When false (production until a real
	// gateway refund capability is wired), refund requests are rejected instead
	// of silently crediting the internal wallet and marking the order REFUNDED
	// without actually refunding the gateway. Prevents fake refunds.
	refundsEnabled bool
	users          identity.UserRepository
	mail           notification.EmailSender
	siteURL        string
	notifier       *NotifierService
	leads          *LeadService
	plus           *PlusService // activates Plus subscriptions on payment (000066)
}

// WithPlus wires the YK-Virtual Plus service so a paid PLUS_SUBSCRIPTION order
// item activates the subscription in the same settlement transaction.
func (s *PaymentService) WithPlus(p *PlusService) *PaymentService {
	s.plus = p
	return s
}

// SetRefundsEnabled controls whether refunds are allowed. Production must keep
// this OFF until a certified gateway refund flow exists (YK-006).
func (s *PaymentService) SetRefundsEnabled(v bool) { s.refundsEnabled = v }

func NewPaymentService(uows repository.UnitOfWorkFactory,
	providers map[payment.PaymentProvider]payment_provider.Provider,
	audit identity.AuditService, escrowRead payment.EscrowHoldRepository) *PaymentService {

	ps := &PaymentService{
		uows:           uows,
		providers:      providers,
		audit:          audit,
		escrowRead:     escrowRead,
		HoldPeriod:     72 * time.Hour,
		Clock:          time.Now,
		refundsEnabled: true, // default ON for dev/tests; production disables it (YK-006)
	}
	ps.PayoutSvc = NewPayoutService(uows, audit, ps.Clock)
	return ps
}

// WithReferrals wires the referral qualifier (called after payment success).
func (s *PaymentService) WithReferrals(r ReferralQualifier) *PaymentService {
	s.referrals = r
	return s
}

// WithReceipts wires best-effort branded receipt emails after a payment is
// confirmed (manual or webhook). A mail failure never fails the HTTP confirm.
func (s *PaymentService) WithReceipts(users identity.UserRepository, mail notification.EmailSender, siteURL string) *PaymentService {
	s.users = users
	s.mail = mail
	s.siteURL = siteURL
	return s
}

// WithWhatsApp wires best-effort WhatsApp confirmations (to the payer when
// their phone is on file, and to the admin number for money movement). A
// notification failure never fails the HTTP confirm.
func (s *PaymentService) WithWhatsApp(n *NotifierService) *PaymentService {
	s.notifier = n
	return s
}

// WithLeads wires the conversion funnel: when an order is settled, any open
// enrollment-started lead for the payer flips to CONVERTED (best-effort).
func (s *PaymentService) WithLeads(l *LeadService) *PaymentService {
	s.leads = l
	return s
}

func (s *PaymentService) emailReceipt(ctx context.Context, order *payment.Order) {
	if s.mail == nil || s.users == nil || order == nil {
		return
	}
	user, err := s.users.FindByID(ctx, order.ParentUserID)
	if err != nil || user == nil || strings.TrimSpace(user.Email) == "" {
		return
	}
	base := strings.TrimRight(s.siteURL, "/")
	if base == "" {
		base = "https://virtual.ykaycollege.com"
	}
	link := base + "/receipts/" + order.ID.String()
	amount := fmt.Sprintf("%.2f %s", order.TotalAmount, order.Currency)
	body := notification.BrandEmail(
		`<h1 style="margin:0 0 12px;font-size:20px;color:#013920;">Payment received</h1>` +
			`<p style="margin:0 0 16px;">Thank you. Your YK-Virtual payment is confirmed.</p>` +
			`<p style="margin:0 0 8px;"><strong>Order</strong> ` + order.OrderNumber + `</p>` +
			`<p style="margin:0 0 20px;"><strong>Amount</strong> ` + amount + `</p>` +
			`<p><a href="` + link + `" style="display:inline-block;background:#70F250;color:#013920;padding:12px 24px;border-radius:10px;text-decoration:none;font-weight:700;">View / print receipt</a></p>` +
			`<p style="margin:20px 0 0;color:#8794AC;font-size:13px;">Keep this email for your records. You can print or save a PDF from the receipt page.</p>`,
	)
	if err := s.mail.Send(ctx, user.Email, "Your YK-Virtual receipt — "+order.OrderNumber, body); err != nil {
		slog.Error("receipt email failed", "order_id", order.ID, "error", err)
	}
}

// markLeadConverted — closes the funnel: a settled payment flips any open
// enrollment-started lead for the payer to CONVERTED. Best-effort — the
// payment path must never fail because of funnel bookkeeping.
func (s *PaymentService) markLeadConverted(ctx context.Context, userID, cohortID uuid.UUID) {
	if s.leads == nil {
		return
	}
	go func() {
		lctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		s.leads.MarkConvertedForCohort(lctx, userID, cohortID)
	}()
}

// whatsappConfirmation — best-effort WhatsApp messages after a payment is
// confirmed: a thank-you to the payer (when their phone is on file) and a
// money-movement alert to the admin number. Never fails the confirm path.
func (s *PaymentService) whatsappConfirmation(ctx context.Context, order *payment.Order) {
	if s.notifier == nil || order == nil {
		return
	}
	amount := fmt.Sprintf("%.2f %s", order.TotalAmount, order.Currency)

	// Payer confirmation.
	if s.users != nil {
		if user, err := s.users.FindByID(ctx, order.ParentUserID); err == nil && user != nil {
			userID := user.ID
			msg := "🎉 YK-Virtual: your payment is confirmed!\nOrder " + order.OrderNumber +
				"\nAmount: " + amount +
				"\nYour enrollment is now active — see your dashboard for classes."
			if err := s.notifier.NotifyUser(ctx, user.Phone, &userID, msg); err != nil {
				slog.Error("whatsapp payment confirm failed", "order_id", order.ID, "error", err)
			}
		}
	}

	// Admin alert.
	if WhatsAppAdminNumber() != "" {
		adminMsg := "💰 YK-Virtual: payment received\nOrder " + order.OrderNumber + "\nAmount: " + amount
		go func() {
			nctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.notifier.NotifyAdmin(nctx, "Payment received — "+order.OrderNumber, adminMsg); err != nil {
				slog.Error("whatsapp admin payment alert failed", "order_id", order.ID, "error", err)
			}
		}()
	}
}

// --- Payment initiation ---

type InitiatePaymentInput struct {
	OrderID     uuid.UUID
	Provider    payment.PaymentProvider
	PayerEmail  string
	CallbackURL string
	// ActorUserID — the authenticated user initiating payment. YK-010: payment
	// must only be initiated by the order's owner; an empty value is rejected.
	ActorUserID uuid.UUID
	RequestID   *string
	TraceID     *string
}

type InitiationResult struct {
	Payment     *payment.Payment
	PaymentLink string
}

// createLink — prefers the callback-aware capability when the caller supplied
// an order-specific return URL; falls back to the plain link otherwise.
func createLink(p payment_provider.Provider, amount float64, currency, reference, email, callbackURL string) (string, error) {
	if callbackURL != "" {
		if c, ok := p.(payment_provider.CallbackLinkCreator); ok {
			return c.CreatePaymentLinkWithCallback(amount, currency, reference, email, callbackURL)
		}
	}
	return p.CreatePaymentLink(amount, currency, reference, email)
}

func (s *PaymentService) InitiatePayment(ctx context.Context, in InitiatePaymentInput) (*InitiationResult, error) {
	provider, ok := s.providers[in.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported provider %s", domain.ErrInvalidInput, in.Provider)
	}
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()

	order, err := uow.Orders().GetByID(ctx, in.OrderID)
	if err != nil {
		return nil, err
	}
	// YK-010: IDOR — the order must belong to the authenticated actor. Reject
	// unauthenticated initiation and cross-user order access.
	if in.ActorUserID == uuid.Nil {
		return nil, fmt.Errorf("%w: authentication required to initiate payment", domain.ErrUnauthorized)
	}
	if order.ParentUserID != in.ActorUserID {
		return nil, fmt.Errorf("%w: cannot initiate payment for another user's order", domain.ErrForbidden)
	}
	if order.Status != payment.OrderPending {
		return nil, fmt.Errorf("%w: order %s is %s (not PENDING)", domain.ErrConflict, order.OrderNumber, order.Status)
	}

	// M5: a 100% coupon produces a ₦0 PENDING order. No gateway accepts a
	// zero charge and no webhook will ever arrive, so the order (and the
	// seat it reserves) used to be stuck PENDING until the abandon sweep
	// cancelled it. Settle it right here through the normal settlement
	// function — no gateway call.
	if payment_provider.ToMinorUnits(order.TotalAmount) <= 0 {
		p, cohortID, err := s.settleZeroTotalInUOW(ctx, uow, order, in.RequestID, in.TraceID)
		if err != nil {
			return nil, err
		}
		if err := uow.Commit(ctx); err != nil {
			return nil, err
		}
		s.emailReceipt(ctx, order)
		if cohortID != uuid.Nil {
			s.markLeadConverted(ctx, order.ParentUserID, cohortID)
		}
		// Nothing to pay: send the client straight to the receipt/callback.
		return &InitiationResult{Payment: p, PaymentLink: in.CallbackURL}, nil
	}

	// Reuse an existing PENDING payment for this order+provider (idempotent initiate).
	if existing, err := uow.Payments().GetByOrderID(ctx, in.OrderID); err == nil {
		for i := range existing {
			p := existing[i]
			if p.Status == payment.PaymentPending && p.Provider == in.Provider && p.ProviderReference != nil {
				link, lerr := createLink(provider, order.TotalAmount, order.Currency, *p.ProviderReference, in.PayerEmail, in.CallbackURL)
				if lerr != nil {
					return nil, fmt.Errorf("create payment link: %w", lerr)
				}
				if err := uow.Commit(ctx); err != nil {
					return nil, err
				}
				cp := p
				return &InitiationResult{Payment: &cp, PaymentLink: link}, nil
			}
		}
	}

	reference := strings.ToUpper(fmt.Sprintf("%s-%s", order.OrderNumber, uuid.NewString()[:8]))
	metadata := map[string]any{
		"order_number": order.OrderNumber,
		"callback_url": in.CallbackURL,
		"payer_email":  in.PayerEmail,
		"initiated_at": time.Now().UTC().Format(time.RFC3339),
	}
	metaJSON, _ := json.Marshal(metadata)
	metaStr := string(metaJSON)

	p := &payment.Payment{
		OrderID:           order.ID,
		Provider:          in.Provider,
		ProviderReference: &reference,
		Amount:            order.TotalAmount,
		Currency:          order.Currency,
		Status:            payment.PaymentPending,
		Metadata:          &metaStr,
	}
	if err := uow.Payments().Create(ctx, p); err != nil {
		return nil, err
	}

	link, err := createLink(provider, order.TotalAmount, order.Currency, reference, in.PayerEmail, in.CallbackURL)
	if err != nil {
		_ = uow.Payments().UpdateStatus(ctx, p.ID, payment.PaymentFailed, nil)
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "payment",
			&p.ID, nil, map[string]any{"action": "initiate_failed", "provider": in.Provider, "error": err.Error()},
			in.RequestID, in.TraceID)
		_ = uow.Commit(ctx)
		return nil, fmt.Errorf("create payment link: %w", err)
	}

	_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "payment",
		&p.ID, nil, map[string]any{"action": "initiated", "provider": in.Provider,
			"reference": reference, "amount": p.Amount, "order_number": order.OrderNumber},
		in.RequestID, in.TraceID)

	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}
	return &InitiationResult{Payment: p, PaymentLink: link}, nil
}

// settleZeroTotalInUOW — settles a zero-total order (100% discount) inside
// the caller's unit of work via settleSuccessInUOW, exactly like a paid
// order minus the gateway: a zero-amount MANUAL payment row records the
// settlement, the order CAS PENDING→PAID arbitrates concurrency, and the
// enrolment/package/Plus side effects run once. No escrow hold is created
// (createEscrowHold skips zero amounts — there is no money to hold).
func (s *PaymentService) settleZeroTotalInUOW(ctx context.Context, uow repository.UnitOfWork,
	order *payment.Order, reqID, traceID *string) (*payment.Payment, uuid.UUID, error) {

	if payment_provider.ToMinorUnits(order.TotalAmount) > 0 {
		return nil, uuid.Nil, fmt.Errorf("%w: order %s is not a zero-total order", domain.ErrConflict, order.OrderNumber)
	}
	now := s.Clock().UTC()
	ref := fmt.Sprintf("FREE-%s-%s", order.OrderNumber, uuid.NewString()[:8])
	metaBytes, _ := json.Marshal(map[string]string{"type": "zero_total", "note": "fully discounted order — no gateway charge"})
	meta := string(metaBytes)
	p := &payment.Payment{
		OrderID:           order.ID,
		Provider:          payment.ProviderManual,
		ProviderReference: &ref,
		Amount:            0,
		Currency:          order.Currency,
		Status:            payment.PaymentPending, // flipped to SUCCESS by the settlement CAS winner
		Metadata:          &meta,
	}
	if err := uow.Payments().Create(ctx, p); err != nil {
		return nil, uuid.Nil, err
	}
	cohortID, settled, err := s.settleSuccessInUOW(ctx, uow, p, order, now)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if !settled {
		return nil, uuid.Nil, fmt.Errorf("%w: order %s was settled concurrently", domain.ErrConflict, order.OrderNumber)
	}
	p.Status = payment.PaymentSuccess
	p.PaidAt = &now
	_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "payment",
		&p.ID, nil, map[string]any{"action": "zero_total_settled", "reference": ref,
			"order_number": order.OrderNumber, "discount": order.DiscountAmount}, reqID, traceID)
	return p, cohortID, nil
}

// --- Webhook processing (idempotent, signature-verified) ---

type WebhookResult struct {
	Processed bool       `json:"processed"`
	Duplicate bool       `json:"duplicate,omitempty"`
	Ignored   bool       `json:"ignored,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	PaymentID *uuid.UUID `json:"payment_id,omitempty"`
}

type webhookPayload struct {
	Event string `json:"event"`
	Data  struct {
		Reference string  `json:"reference"` // paystack
		TxRef     string  `json:"tx_ref"`    // flutterwave
		Amount    float64 `json:"amount"`
		Currency  string  `json:"currency"`
		Status    string  `json:"status"`
		// Transfer (payout) events only.
		TransferCode    string `json:"transfer_code"`
		Reason          string `json:"reason"`
		GatewayResponse string `json:"gateway_response"`
		Message         string `json:"message"`
	} `json:"data"`
}

func (s *PaymentService) ProcessWebhook(ctx context.Context, providerName payment.PaymentProvider, payload []byte, signature, secret string) (*WebhookResult, error) {
	provider, ok := s.providers[providerName]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported provider %s", domain.ErrInvalidInput, providerName)
	}

	var parsed webhookPayload
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("%w: malformed payload", domain.ErrInvalidInput)
	}
	reference := parsed.Data.Reference
	if reference == "" {
		reference = parsed.Data.TxRef
	}
	if reference == "" {
		return nil, fmt.Errorf("%w: payload has no reference", domain.ErrInvalidInput)
	}

	valid := provider.VerifyWebhookSignature(payload, signature, secret)

	// M4: transfer.* events are about OUTBOUND tutor payouts, not about a
	// customer payment — they used to fall through to the payment lookup and
	// were dropped as "no_matching_payment", so a transfer the bank left
	// "pending" stayed PENDING forever. Their idempotency key includes the
	// event name: one transfer legitimately produces several terminal-looking
	// events over time (success, then reversed) under the same reference.
	isTransfer := isTransferEvent(parsed)
	webhookKey := reference
	if isTransfer {
		webhookKey = truncateKey(strings.ToLower(strings.TrimSpace(parsed.Event)) + ":" + reference)
	}

	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	// Rollback is a no-op after a successful Commit (and on the memory UoW).
	defer func() { uow.Rollback() }()

	// Idempotent insert: UNIQUE provider_reference. A concurrent duplicate
	// delivery hits ErrAlreadyExists and we replay the existing state.
	webhook := &payment.PaymentWebhook{
		Provider:          providerName,
		ProviderReference: webhookKey,
		Payload:           string(payload),
		SignatureValid:    valid,
	}
	if err := uow.Webhooks().Create(ctx, webhook); err != nil {
		if !errors.Is(err, domain.ErrAlreadyExists) {
			return nil, err
		}
		// Duplicate delivery: the failed INSERT aborted this transaction.
		// Discard it and continue on a FRESH transaction reading the
		// winner's row (a lookup on the aborted tx returns
		// "current transaction is aborted" — load-test verified).
		uow.Rollback()
		uow, err = s.uows.Begin(ctx)
		if err != nil {
			return nil, err
		}
		existing, gerr := uow.Webhooks().GetByProviderReference(ctx, providerName, webhookKey)
		if gerr != nil {
			return nil, gerr
		}
		if existing.Processed {
			return &WebhookResult{Processed: true, Duplicate: true, Reason: "already_processed"}, nil
		}
		webhook = existing // unprocessed duplicate: continue processing
	}

	if !valid {
		// Persist for forensics; do not process. Transport maps to 400 so the
		// provider flags the delivery.
		_ = uow.Commit(ctx)
		return nil, fmt.Errorf("%w: signature verification failed", domain.ErrInvalidSignature)
	}

	if isTransfer {
		return s.processTransferWebhook(ctx, uow, webhook, parsed, reference)
	}

	if !isSuccessEvent(providerName, parsed) {
		// M10: do NOT mark the reference processed. The webhook row is keyed
		// by the payment reference, and a non-terminal event (charge.failed
		// on the first card attempt, a "pending" bank transfer, …) is often
		// followed by the real success for the SAME reference — marking it
		// processed here made that later success a silent "already_processed"
		// duplicate and the paid order never settled. The row stays
		// unprocessed (kept for forensics) and is only consumed by a terminal
		// outcome below.
		_ = uow.Commit(ctx)
		return &WebhookResult{Processed: true, Ignored: true, Reason: "non_success_event"}, nil
	}

	paymentRow, err := uow.Payments().GetByProviderReference(ctx, providerName, reference)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			// No matching payment: log + consume the webhook (nothing to charge).
			_ = uow.Webhooks().MarkProcessed(ctx, webhook.ID)
			_ = uow.Commit(ctx)
			return &WebhookResult{Processed: true, Ignored: true, Reason: "no_matching_payment"}, nil
		}
		return nil, err
	}

	// Idempotency: already SUCCESS → acknowledge, do not mutate again.
	if paymentRow.Status == payment.PaymentSuccess {
		_ = uow.Webhooks().MarkProcessed(ctx, webhook.ID)
		_ = uow.Commit(ctx)
		return &WebhookResult{Processed: true, Duplicate: true, Reason: "payment_already_success", PaymentID: &paymentRow.ID}, nil
	}

	// Amount reconciliation guard: reject over/under-credits.
	if err := s.checkAmount(providerName, parsed.Data.Amount, paymentRow.Amount); err != nil {
		_ = uow.Webhooks().MarkProcessed(ctx, webhook.ID)
		_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayment, "payment_webhook", &webhook.ID,
			nil, map[string]any{"action": "amount_mismatch", "received": parsed.Data.Amount, "expected": paymentRow.Amount},
			nil, nil)
		_ = uow.Commit(ctx)
		return nil, err
	}

	// Currency reconciliation guard: a numerically-equal amount in a different
	// currency must never settle the order (e.g. 1,000 USD vs 1,000 NGN).
	if c := strings.TrimSpace(parsed.Data.Currency); c != "" && !strings.EqualFold(c, paymentRow.Currency) {
		_ = uow.Webhooks().MarkProcessed(ctx, webhook.ID)
		_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayment, "payment_webhook", &webhook.ID,
			nil, map[string]any{"action": "currency_mismatch", "received": c, "expected": paymentRow.Currency},
			nil, nil)
		_ = uow.Commit(ctx)
		return nil, fmt.Errorf("%w: currency mismatch received=%s expected=%s", domain.ErrInvalidInput, c, paymentRow.Currency)
	}

	now := s.Clock().UTC()
	order, err := uow.Orders().GetByID(ctx, paymentRow.OrderID)
	if err != nil {
		return nil, err
	}

	cohortID, settled, err := s.settleSuccessInUOW(ctx, uow, paymentRow, order, now)
	if err != nil {
		return nil, err
	}
	if !settled {
		// Duplicate settlement: this order is already PAID (a concurrent
		// webhook / verify / manual confirm won the exactly-once race). The
		// gateway captured funds against an already-settled order — ack the
		// provider (200, no retry storm) and record a durable anomaly so
		// ops reconciliation can refund the over-capture via the payments
		// runbook. Side effects (escrow/enrollment/rewards) never re-run.
		_ = uow.Webhooks().MarkProcessed(ctx, webhook.ID)
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "payment_webhook",
			&webhook.ID, nil, map[string]any{
				"action": "duplicate_settlement_blocked", "reference": reference,
				"amount": paymentRow.Amount, "currency": paymentRow.Currency,
				"order_number": order.OrderNumber,
				"note":         "gateway captured funds for an already-PAID order — refund via payments runbook",
			}, nil, nil)
		if err := uow.Commit(ctx); err != nil {
			return nil, err
		}
		return &WebhookResult{Processed: true, Duplicate: true, Reason: "order_already_settled", PaymentID: &paymentRow.ID}, nil
	}

	if err := uow.Webhooks().MarkProcessed(ctx, webhook.ID); err != nil {
		return nil, err
	}
	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}
	s.emailReceipt(ctx, order)
	s.whatsappConfirmation(ctx, order)
	if cohortID != uuid.Nil {
		s.markLeadConverted(ctx, order.ParentUserID, cohortID)
	}
	return &WebhookResult{Processed: true, PaymentID: &paymentRow.ID}, nil
}

// settleSuccessInUOW — the single settlement path shared by the webhook, the
// payer-facing verify endpoint (F-3) and the admin manual-confirm flow. Runs
// inside the caller's UoW: order PENDING→PAID (the exactly-once arbiter),
// payment → SUCCESS, referral qualification, enrolment confirmation,
// private-package / Plus activation, escrow hold and audit entries.
//
// Returns settled=false when the caller LOST the settlement race — a
// concurrent settler already moved the order out of PENDING. The caller must
// acknowledge the event as a duplicate and MUST NOT run any further side
// effects (this is what makes double escrow holds / double rewards
// structurally impossible under webhook↔verify↔manual races).
// The caller commits and sends the receipt notifications.
func (s *PaymentService) settleSuccessInUOW(ctx context.Context, uow repository.UnitOfWork,
	paymentRow *payment.Payment, order *payment.Order, now time.Time) (uuid.UUID, bool, error) {
	// Exactly-once guard: atomic settle transition (PENDING|CANCELLED →
	// PAID). Postgres re-evaluates the predicate after the row lock is
	// released, so exactly one concurrent settler wins; everyone else
	// observes settled=false. CANCELLED is included for the designed
	// "late webhook after checkout-abandon expiry" revival.
	settled, err := uow.Orders().TryMarkPaid(ctx, order.ID)
	if err != nil {
		return uuid.Nil, false, err
	}
	if !settled {
		return uuid.Nil, false, nil
	}
	if err := uow.Payments().UpdateStatus(ctx, paymentRow.ID, payment.PaymentSuccess, &now); err != nil {
		return uuid.Nil, false, err
	}
	// M5: if the checkout-abandon sweep cancelled this order it also gave the
	// coupon use back; a late payment revives the order WITH its discount, so
	// the redemption counts again (no-op when nothing was released).
	if _, err := uow.Coupons().ReclaimByOrder(ctx, order.ID); err != nil {
		return uuid.Nil, false, err
	}
	if s.referrals != nil {
		// Referral rewards qualify on first paid order (idempotent: ledger
		// idempotency key + unique reward row make replays no-ops).
		if err := s.referrals.QualifyOnOrderPaid(ctx, order.ParentUserID, order.ID); err != nil {
			return uuid.Nil, false, err
		}
	}

	// Confirm the cohort enrollment tied to this order.
	cohortID, err := s.confirmEnrollment(ctx, uow, order.ID, now)
	if err != nil {
		return uuid.Nil, false, err
	}
	// YK-004: a private-tuition package becomes ACTIVE only now, in the same
	// transaction that records the payment as successful — never before.
	if err := s.activatePrivatePackages(ctx, uow, order.ID); err != nil {
		return uuid.Nil, false, err
	}
	// YK-Virtual Plus: a paid PLUS_SUBSCRIPTION order item activates (or renews)
	// the user's subscription in the same settlement transaction — access is
	// granted only after the money actually clears.
	if err := s.activatePlusOnPaid(ctx, uow, order); err != nil {
		return uuid.Nil, false, err
	}

	// Escrow hold: money is captured but not yet released to the tutor.
	hold, err := s.createEscrowHold(ctx, uow, order, paymentRow, now)
	if err != nil {
		return uuid.Nil, false, err
	}

	_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "order",
		&order.ID, map[string]any{"status": payment.OrderPending}, map[string]any{"status": payment.OrderPaid},
		nil, nil)
	if hold != nil {
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "escrow_hold",
			&hold.ID, nil, map[string]any{"action": "held", "amount": hold.Amount, "release_at": hold.ReleaseAt},
			nil, nil)
	}
	return cohortID, true, nil
}

// confirmEnrollment flips the cohort enrollment linked to the order to
// CONFIRMED once payment succeeds (private bookings have no enrollment row).
func (s *PaymentService) confirmEnrollment(ctx context.Context, uow repository.UnitOfWork,
	orderID uuid.UUID, now time.Time) (uuid.UUID, error) {

	order, err := uow.Orders().GetByID(ctx, orderID)
	if err != nil {
		return uuid.Nil, err
	}
	items, err := uow.Orders().ListItems(ctx, orderID)
	if err != nil {
		return uuid.Nil, err
	}
	for _, it := range items {
		if it.ItemType != "COHORT" {
			continue
		}
		enrollment, err := uow.Enrollments().GetByCohortAndStudent(ctx, it.ReferenceID, *order.StudentID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			return uuid.Nil, err
		}
		if enrollment.Status == booking.EnrollmentConfirmed {
			return it.ReferenceID, nil
		}
		// Late webhook after the seat-leak cron expired this checkout: the
		// seat was released, so confirming must re-take it.
		if enrollment.Status == booking.EnrollmentCancelled {
			if err := uow.Cohorts().IncrementEnrolledCount(ctx, it.ReferenceID, 1); err != nil && !errors.Is(err, domain.ErrNotFound) {
				return uuid.Nil, err
			}
		}
		if err := uow.Enrollments().UpdateStatus(ctx, enrollment.ID, booking.EnrollmentConfirmed); err != nil {
			return uuid.Nil, err
		}
		// Enrolled students see their cohort immediately: link the learner to
		// every upcoming lesson of the cohort (idempotent).
		if _, err := uow.LessonLinks().LinkStudentToCohortLessons(ctx, it.ReferenceID, *order.StudentID, now); err != nil {
			return uuid.Nil, err
		}
		return it.ReferenceID, nil
	}
	return uuid.Nil, nil
}

// activatePrivatePackages — flips every PRIVATE_PACKAGE order item to ACTIVE
// (YK-004). Called only inside the settlement transaction after the order is
// marked paid, so a package can never be active before payment succeeds.
// Idempotent: already-ACTIVE packages are left as-is.
func (s *PaymentService) activatePrivatePackages(ctx context.Context, uow repository.UnitOfWork, orderID uuid.UUID) error {
	items, err := uow.Orders().ListItems(ctx, orderID)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.ItemType != "PRIVATE_PACKAGE" {
			continue
		}
		pkg, err := uow.PrivatePackages().GetByID(ctx, it.ReferenceID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				continue
			}
			return err
		}
		if pkg.Status == booking.PrivatePackageActive {
			continue
		}
		if err := uow.PrivatePackages().UpdateStatus(ctx, pkg.ID, booking.PrivatePackageActive); err != nil {
			return err
		}
	}
	return nil
}

// activatePlusOnPaid — a PLUS_SUBSCRIPTION order item activates (or renews)
// the payer's YK-Virtual Plus subscription only once the order is PAID, inside the
// same transaction that records the payment. The plan_code is carried in the
// item's reference. Idempotent for a given term (a new subscription row is
// created per paid term; the entitlement check just needs one active row).
func (s *PaymentService) activatePlusOnPaid(ctx context.Context, uow repository.UnitOfWork, order *payment.Order) error {
	if s.plus == nil {
		return nil
	}
	items, err := uow.Orders().ListItems(ctx, order.ID)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.ItemType != "PLUS_SUBSCRIPTION" {
			continue
		}
		plan, err := uow.Plus().GetPlanByID(ctx, it.ReferenceID)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return fmt.Errorf("%w: plus plan not found", domain.ErrInvalidInput)
			}
			return err
		}
		planCode := plan.Code
		now := s.Clock().UTC()
		var endsAt time.Time
		if plan.Billing == "ANNUAL" {
			endsAt = now.AddDate(1, 0, 0)
		} else {
			endsAt = now.AddDate(0, 1, 0)
		}
		sub := &plus.Subscription{
			UserID: order.ParentUserID, PlanCode: planCode,
			Status: plus.SubActive, StartedAt: now, EndsAt: endsAt, AutoRenew: true,
		}
		if err := uow.Plus().Activate(ctx, sub); err != nil {
			return err
		}
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "plus_subscription",
			&sub.ID, nil, map[string]any{"plan": planCode, "action": "paid_activate", "order_id": order.ID.String()},
			nil, nil)
	}
	return nil
}

// createEscrowHold — the tutor (cohort tutor or package tutor) is the
// eventual payee. release_at = now + HoldPeriod ⇒ the expire_stale_booking_holds
// cron auto-releases (Tuteria parity: confirm or 3-day auto).
func (s *PaymentService) createEscrowHold(ctx context.Context, uow repository.UnitOfWork,
	order *payment.Order, p *payment.Payment, now time.Time) (*payment.EscrowHold, error) {

	if p.Amount <= 0 {
		// Zero-total order (100% coupon): no money was captured, so there is
		// nothing to hold or pay out.
		return nil, nil
	}
	tutorID, err := s.orderPayee(ctx, uow, order.ID)
	if err != nil {
		return nil, err
	}
	if tutorID == nil {
		// No tutor yet (cohort not assigned): funds remain captured but
		// un-held. The hold is created by BackfillEscrowHoldsForCohort when
		// an admin assigns the tutor, and by the worker's
		// BackfillMissingEscrowHolds sweep (H1) — before that fix nothing
		// ever created it and the tutor was never paid.
		return nil, nil
	}
	releaseAt := now.Add(s.HoldPeriod)
	hold := &payment.EscrowHold{
		OrderID:        order.ID,
		PaymentID:      p.ID,
		TutorProfileID: *tutorID,
		Amount:         p.Amount,
		Status:         payment.EscrowHeld,
		ReleaseAt:      &releaseAt,
	}
	if err := uow.Escrow().Create(ctx, hold); err != nil {
		return nil, err
	}
	return hold, nil
}

// checkAmount — normalized amount reconciliation (paystack amount is in kobo).
func (s *PaymentService) checkAmount(provider payment.PaymentProvider, received, expected float64) error {
	if received <= 0 {
		return fmt.Errorf("%w: webhook amount missing or non-positive", domain.ErrInvalidInput)
	}
	// H3: compare in INTEGER minor units, never with a float tolerance. The
	// gateway was sent ToMinorUnits(expected); Paystack echoes that integer
	// back (kobo), Flutterwave echoes major units. A ±0.01 float window both
	// rejected legitimately paid orders (when the charged kobo had been
	// truncated) and accepted a one-kobo underpayment.
	want := payment_provider.ToMinorUnits(expected)
	var got int64
	if provider == payment.ProviderPaystack {
		got = int64(math.Round(received)) // already kobo
	} else {
		got = payment_provider.ToMinorUnits(received)
	}
	if got != want {
		return fmt.Errorf("%w: amount mismatch received=%.2f expected=%.2f", domain.ErrInvalidInput,
			payment_provider.FromMinorUnits(got), expected)
	}
	return nil
}

// isSuccessEvent — does this webhook say "the customer's payment succeeded"?
//
// M10: any "*.completed" event used to count as success regardless of
// data.status. Flutterwave sends charge.completed for FAILED charges too
// (data.status = "failed"), so a failed card attempt settled the order.
// Rules now:
//   - only charge/payment events can settle a payment (transfer.* is routed
//     to the payout handler before this is called);
//   - Flutterwave: data.status must be "successful"/"success";
//   - an explicit non-success data.status always wins over the event name;
//   - Paystack "charge.success" (status "success") is the success event.
func isSuccessEvent(provider payment.PaymentProvider, p webhookPayload) bool {
	ev := strings.ToLower(strings.TrimSpace(p.Event))
	status := strings.ToLower(strings.TrimSpace(p.Data.Status))
	statusOK := status == "success" || status == "successful"
	if strings.HasPrefix(ev, "transfer.") || strings.HasPrefix(ev, "refund.") {
		return false
	}
	if provider == payment.ProviderFlutterwave {
		return statusOK
	}
	if status != "" && !statusOK {
		return false
	}
	if strings.HasSuffix(ev, ".success") {
		return true
	}
	// "*.completed" and event-less payloads need an explicit success status.
	return statusOK
}

// isTransferEvent — provider events about an outbound transfer (payout).
func isTransferEvent(p webhookPayload) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Event)), "transfer.")
}

// truncateKey keeps a webhook idempotency key inside the
// payment_webhooks.provider_reference VARCHAR(255) column.
func truncateKey(k string) string {
	if len(k) > 255 {
		return k[:255]
	}
	return k
}

// orderPayee — the tutor who is eventually paid for an order: the cohort's
// tutor or the private package's tutor. nil when the cohort has no tutor yet.
func (s *PaymentService) orderPayee(ctx context.Context, uow repository.UnitOfWork, orderID uuid.UUID) (*uuid.UUID, error) {
	items, err := uow.Orders().ListItems(ctx, orderID)
	if err != nil {
		return nil, err
	}
	var tutorID *uuid.UUID
	for _, it := range items {
		switch it.ItemType {
		case "COHORT":
			cohort, err := uow.Cohorts().GetByID(ctx, it.ReferenceID)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return nil, err
			}
			if err == nil {
				tutorID = cohort.TutorProfileID
			}
		case "PRIVATE_PACKAGE":
			pkg, err := uow.PrivatePackages().GetByID(ctx, it.ReferenceID)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return nil, err
			}
			if err == nil {
				tutorID = &pkg.TutorProfileID
			}
		}
	}
	return tutorID, nil
}

// BackfillEscrowHoldsForCohort — H1. Creates the missing escrow hold for
// every PAID order of the cohort that has none (the cohort had no tutor when
// those payments settled, so settlement skipped the hold and the tutor would
// never have been paid). Call it right after a tutor is assigned.
//
// Each order is fixed in its own transaction and the function is idempotent:
// the candidate query excludes orders that already have a hold, the hold is
// re-checked inside the transaction, and uq_escrow_holds_order_id is the
// storage-level backstop for a concurrent run (assignment + worker sweep) —
// the loser's transaction simply rolls back. Returns the number created.
func (s *PaymentService) BackfillEscrowHoldsForCohort(ctx context.Context, cohortID uuid.UUID) (int, error) {
	return s.backfillEscrowHolds(ctx, &cohortID, 500)
}

// BackfillMissingEscrowHolds — the same backfill across ALL cohorts that now
// have a tutor; run from the worker at boot and on its periodic sweep so
// orders paid before the fix (and any assignment that bypassed the hook)
// are repaired. Bounded by limit per run; oldest orders first.
func (s *PaymentService) BackfillMissingEscrowHolds(ctx context.Context, limit int) (int, error) {
	return s.backfillEscrowHolds(ctx, nil, limit)
}

func (s *PaymentService) backfillEscrowHolds(ctx context.Context, cohortID *uuid.UUID, limit int) (int, error) {
	if limit < 1 {
		limit = 200
	}
	readUow, err := s.uows.Begin(ctx)
	if err != nil {
		return 0, err
	}
	orderIDs, err := readUow.Escrow().ListPaidOrderIDsMissingHold(ctx, cohortID, limit)
	readUow.Rollback()
	if err != nil {
		return 0, err
	}
	created := 0
	var firstErr error
	for _, orderID := range orderIDs {
		ok, err := s.backfillEscrowHoldForOrder(ctx, orderID)
		if err != nil {
			// One bad order must not block the rest of the sweep.
			slog.Error("escrow backfill: order failed", "order_id", orderID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ok {
			created++
		}
	}
	return created, firstErr
}

// backfillEscrowHoldForOrder — one order, one transaction.
func (s *PaymentService) backfillEscrowHoldForOrder(ctx context.Context, orderID uuid.UUID) (bool, error) {
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer uow.Rollback()

	order, err := uow.Orders().GetByID(ctx, orderID)
	if err != nil {
		return false, err
	}
	if order.Status != payment.OrderPaid {
		return false, nil // refunded/cancelled since the scan
	}
	if holds, err := uow.Escrow().GetByOrderID(ctx, orderID); err != nil {
		return false, err
	} else if len(holds) > 0 {
		return false, nil // already held (idempotent)
	}
	payments, err := uow.Payments().GetByOrderID(ctx, orderID)
	if err != nil {
		return false, err
	}
	paid := firstSuccessfulPayment(payments)
	if paid == nil {
		return false, nil // PAID without a SUCCESS payment row — nothing to hold against
	}
	now := s.Clock().UTC()
	// The hold period starts when the tutor becomes the payee (now), not at
	// the original payment: the parent keeps the full dispute window.
	hold, err := s.createEscrowHold(ctx, uow, order, paid, now)
	if err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			return false, nil // concurrent backfill won the unique index
		}
		return false, err
	}
	if hold == nil {
		return false, nil // still no tutor / zero-amount order
	}
	_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayment, "escrow_hold",
		&hold.ID, nil, map[string]any{"action": "held_backfill", "amount": hold.Amount,
			"release_at": hold.ReleaseAt, "order_id": order.ID.String(),
			"tutor_profile_id": hold.TutorProfileID.String()}, nil, nil)
	if err := uow.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// processTransferWebhook — M4: applies a provider transfer event to the
// tutor payout it belongs to. Runs in (and commits) the webhook's unit of
// work. success → PAID; failed/reversed → FAILED with the provider's reason,
// which makes the payout retryable (AdminService.PayoutViaPaystack and
// PayoutService.ConfirmBankPayout both accept FAILED payouts; a retry uses a
// fresh transfer reference). Every transition is a compare-and-set so a
// replayed or out-of-order event cannot un-pay or double-pay.
func (s *PaymentService) processTransferWebhook(ctx context.Context, uow repository.UnitOfWork,
	webhook *payment.PaymentWebhook, parsed webhookPayload, reference string) (*WebhookResult, error) {

	consume := func(reason string, ignored bool, id *uuid.UUID) (*WebhookResult, error) {
		if err := uow.Webhooks().MarkProcessed(ctx, webhook.ID); err != nil {
			return nil, err
		}
		if err := uow.Commit(ctx); err != nil {
			return nil, err
		}
		return &WebhookResult{Processed: true, Ignored: ignored, Reason: reason, PaymentID: id}, nil
	}

	// Locate the payout: our transfer reference ("<payout id>[-rN]") first,
	// then the provider's transfer code.
	var payout *payment.Payout
	attempt := 0
	if id, n, ok := payment.ParseTransferReference(reference); ok {
		if p, err := uow.Payouts().GetByID(ctx, id); err == nil {
			payout, attempt = p, n
		} else if !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
	}
	if payout == nil && parsed.Data.TransferCode != "" {
		if p, err := uow.Payouts().GetByTransferCode(ctx, parsed.Data.TransferCode); err == nil {
			payout = p
		} else if !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
	}
	if payout == nil {
		return consume("no_matching_payout", true, nil)
	}
	// An event for an older attempt (a retry is already in flight) must not
	// touch the current attempt's state.
	if attempt > 0 && payout.TransferAttempts > 0 && attempt != payout.TransferAttempts {
		return consume("stale_transfer_attempt", true, &payout.ID)
	}

	ev := strings.ToLower(strings.TrimSpace(parsed.Event))
	now := s.Clock().UTC()
	switch ev {
	case "transfer.success":
		var ref *string
		if parsed.Data.TransferCode != "" {
			ref = &parsed.Data.TransferCode
		} else if payout.TransferCode != nil {
			ref = payout.TransferCode
		}
		done, err := uow.Payouts().TransitionStatus(ctx, payout.ID,
			[]payment.PayoutStatus{payment.PayoutPending, payment.PayoutProcessing},
			payment.PayoutPaid, ref, &now, nil)
		if err != nil {
			return nil, err
		}
		if !done {
			return consume("payout_not_in_flight", true, &payout.ID)
		}
		_ = uow.Payouts().SetTransferMeta(ctx, payout.ID, ref, false)
		_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayout, "payout",
			&payout.ID, map[string]any{"status": payout.Status}, map[string]any{
				"status": payment.PayoutPaid, "amount": payout.Amount, "currency": payout.Currency,
				"source": "transfer_webhook", "event": ev, "reference": reference,
			}, nil, nil)
		return consume("payout_paid", false, &payout.ID)

	case "transfer.failed", "transfer.reversed":
		reason := strings.TrimSpace(parsed.Data.Reason)
		for _, alt := range []string{parsed.Data.GatewayResponse, parsed.Data.Message} {
			if reason == "" {
				reason = strings.TrimSpace(alt)
			}
		}
		if reason == "" {
			reason = ev
		} else {
			reason = ev + ": " + reason
		}
		from := []payment.PayoutStatus{payment.PayoutPending, payment.PayoutProcessing}
		if ev == "transfer.reversed" {
			// A reversal can arrive after the transfer was reported
			// successful: the money came back, so the tutor is unpaid again.
			from = append(from, payment.PayoutPaid)
		}
		done, err := uow.Payouts().TransitionStatus(ctx, payout.ID, from, payment.PayoutFailed, nil, nil, &reason)
		if err != nil {
			return nil, err
		}
		if !done {
			return consume("payout_not_in_flight", true, &payout.ID)
		}
		// Clear the OTP/transfer-code state so the payout is claimable for a
		// fresh attempt.
		_ = uow.Payouts().SetTransferMeta(ctx, payout.ID, nil, false)
		_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayout, "payout",
			&payout.ID, map[string]any{"status": payout.Status}, map[string]any{
				"status": payment.PayoutFailed, "amount": payout.Amount, "currency": payout.Currency,
				"source": "transfer_webhook", "event": ev, "reason": reason, "reference": reference,
			}, nil, nil)
		slog.Error("payout transfer failed — payout is FAILED and can be retried",
			"payout_id", payout.ID, "event", ev, "reason", reason)
		return consume("payout_failed", false, &payout.ID)
	}
	// transfer.pending / otp / unknown: informational, keep waiting.
	return consume("transfer_event_ignored", true, &payout.ID)
}

// VerifyOrderInput — F-3 payer-facing server-side verification. When the
// gateway webhook is delayed or lost, the payer taps "I've paid — confirm
// now" and the API asks the gateway directly, then settles through the SAME
// code path as the webhook (settleSuccessInUOW).
type VerifyOrderInput struct {
	OrderID     uuid.UUID
	ActorUserID uuid.UUID
	IsAdmin     bool
}

// VerifyOrderResult — outcome for the client. Settled=true means THIS call
// flipped the order to PAID; false means it was already settled, is still
// unpaid, or the gateway has not confirmed yet (gateway_status explains).
type VerifyOrderResult struct {
	OrderNumber   string              `json:"order_number"`
	OrderStatus   payment.OrderStatus `json:"order_status"`
	Settled       bool                `json:"settled"`
	GatewayStatus string              `json:"gateway_status,omitempty"`
}

func (s *PaymentService) VerifyOrder(ctx context.Context, in VerifyOrderInput) (*VerifyOrderResult, error) {
	if in.ActorUserID == uuid.Nil {
		return nil, fmt.Errorf("%w: authentication required to verify an order", domain.ErrUnauthorized)
	}

	readUow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer readUow.Rollback()

	order, err := readUow.Orders().GetByID(ctx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if order.ParentUserID != in.ActorUserID && !in.IsAdmin {
		return nil, fmt.Errorf("%w: cannot verify another user's order", domain.ErrForbidden)
	}

	// Idempotent: an order that already left PENDING needs no gateway call.
	if order.Status != payment.OrderPending {
		return &VerifyOrderResult{OrderNumber: order.OrderNumber, OrderStatus: order.Status}, nil
	}

	// Zero-total (fully discounted) order: there is no gateway attempt to
	// verify — settle it directly (same path as InitiatePayment).
	if payment_provider.ToMinorUnits(order.TotalAmount) <= 0 {
		uow, err := s.uows.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer uow.Rollback()
		fresh, err := uow.Orders().GetByID(ctx, in.OrderID)
		if err != nil {
			return nil, err
		}
		if fresh.Status != payment.OrderPending {
			return &VerifyOrderResult{OrderNumber: fresh.OrderNumber, OrderStatus: fresh.Status}, nil
		}
		_, cohortID, err := s.settleZeroTotalInUOW(ctx, uow, fresh, nil, nil)
		if err != nil {
			return nil, err
		}
		if err := uow.Commit(ctx); err != nil {
			return nil, err
		}
		s.emailReceipt(ctx, fresh)
		if cohortID != uuid.Nil {
			s.markLeadConverted(ctx, fresh.ParentUserID, cohortID)
		}
		return &VerifyOrderResult{OrderNumber: fresh.OrderNumber, OrderStatus: payment.OrderPaid, Settled: true, GatewayStatus: "zero_total"}, nil
	}

	// Find the newest PENDING payment attempt for this order.
	attempts, err := readUow.Payments().GetByOrderID(ctx, in.OrderID)
	if err != nil {
		return nil, err
	}
	var pending *payment.Payment
	for i := range attempts {
		if attempts[i].Status == payment.PaymentPending && attempts[i].ProviderReference != nil {
			pending = &attempts[i] // last PENDING wins (newest attempt)
		}
	}
	if pending == nil {
		return nil, fmt.Errorf("%w: order %s has no pending payment attempt — start payment first",
			domain.ErrConflict, order.OrderNumber)
	}

	provider, ok := s.providers[pending.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported provider %s", domain.ErrInvalidInput, pending.Provider)
	}
	verifier, ok := provider.(payment_provider.TransactionVerifier)
	if !ok {
		return nil, fmt.Errorf("%w: provider %s does not support transaction verification",
			domain.ErrConflict, pending.Provider)
	}

	// Ask the gateway. VerifyTransaction returns MAJOR units (Paystack kobo
	// is converted inside the adapter) so reconciliation compares directly
	// against the recorded amount.
	vr, err := verifier.VerifyTransaction(*pending.ProviderReference)
	if err != nil {
		return nil, fmt.Errorf("gateway verify %s: %w", order.OrderNumber, err)
	}
	if !vr.IsSuccess() {
		// Not paid (yet) — a truthful answer, never an error.
		return &VerifyOrderResult{
			OrderNumber:   order.OrderNumber,
			OrderStatus:   order.Status,
			GatewayStatus: vr.Status,
		}, nil
	}

	// Same reconciliation guards as the webhook: amount and currency must
	// match the recorded payment or the order never settles.
	// H3: integer minor-unit comparison (see checkAmount).
	if vr.Amount <= 0 || !payment_provider.SameAmount(vr.Amount, pending.Amount) {
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "order_verify",
			&order.ID, nil, map[string]any{"action": "amount_mismatch", "received": vr.Amount, "expected": pending.Amount},
			nil, nil)
		return nil, fmt.Errorf("%w: gateway amount %.2f does not match order total %.2f",
			domain.ErrInvalidInput, vr.Amount, pending.Amount)
	}
	if c := strings.TrimSpace(vr.Currency); c != "" && !strings.EqualFold(c, pending.Currency) {
		_ = s.audit.LogStateChange(ctx, &order.ParentUserID, identity.AuditPayment, "order_verify",
			&order.ID, nil, map[string]any{"action": "currency_mismatch", "received": c, "expected": pending.Currency},
			nil, nil)
		return nil, fmt.Errorf("%w: currency mismatch received=%s expected=%s",
			domain.ErrInvalidInput, c, pending.Currency)
	}

	// Settle on a fresh transaction (the read UoW is rolled back above).
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()

	// Re-load under the settlement tx: a concurrently delivered webhook may
	// have settled this payment already (idempotency under race).
	paymentRow, err := uow.Payments().GetByProviderReference(ctx, pending.Provider, *pending.ProviderReference)
	if err != nil {
		return nil, err
	}
	if paymentRow.Status == payment.PaymentSuccess {
		return &VerifyOrderResult{OrderNumber: order.OrderNumber, OrderStatus: payment.OrderPaid}, nil
	}
	freshOrder, err := uow.Orders().GetByID(ctx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if freshOrder.Status != payment.OrderPending {
		return &VerifyOrderResult{OrderNumber: order.OrderNumber, OrderStatus: freshOrder.Status}, nil
	}

	now := s.Clock().UTC()
	cohortID, settled, err := s.settleSuccessInUOW(ctx, uow, paymentRow, freshOrder, now)
	if err != nil {
		return nil, err
	}
	if !settled {
		// A concurrent settler (webhook delivered mid-flight) won the
		// exactly-once race — report the settled truth without re-running
		// side effects; this UoW has written nothing, Rollback is a no-op.
		return &VerifyOrderResult{OrderNumber: freshOrder.OrderNumber, OrderStatus: payment.OrderPaid, GatewayStatus: vr.Status}, nil
	}
	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}

	s.emailReceipt(ctx, freshOrder)
	s.whatsappConfirmation(ctx, freshOrder)
	if cohortID != uuid.Nil {
		s.markLeadConverted(ctx, freshOrder.ParentUserID, cohortID)
	}
	return &VerifyOrderResult{OrderNumber: order.OrderNumber, OrderStatus: payment.OrderPaid, Settled: true, GatewayStatus: vr.Status}, nil
}

// --- Escrow lifecycle ---

type ReleaseMode string

const (
	ReleaseClientConfirm ReleaseMode = "CLIENT_CONFIRM" // parent confirms lessons delivered
	ReleaseAutoExpire    ReleaseMode = "AUTO_EXPIRE"    // cron: release_at passed (3-day auto)
)

func (s *PaymentService) ReleaseEscrow(ctx context.Context, escrowHoldID uuid.UUID,
	mode ReleaseMode, actorID *uuid.UUID, reqID, traceID *string) (*payment.Payout, error) {

	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()

	hold, err := uow.Escrow().GetByID(ctx, escrowHoldID)
	if err != nil {
		return nil, err
	}
	if hold.Status != payment.EscrowHeld {
		return nil, fmt.Errorf("%w: escrow hold %s is %s (not HELD)", domain.ErrConflict, hold.ID, hold.Status)
	}
	order, err := uow.Orders().GetByID(ctx, hold.OrderID)
	if err != nil {
		return nil, err
	}

	now := s.Clock().UTC()
	// YK-007: atomic compare-and-set — only a still-HELD hold transitions, so
	// a concurrent release/refund cannot double-settle the same hold.
	released, err := uow.Escrow().ReleaseIfHeld(ctx, hold.ID, payment.EscrowReleased, &now, nil)
	if err != nil {
		return nil, err
	}
	if !released {
		return nil, fmt.Errorf("%w: escrow hold %s was concurrently released/refunded", domain.ErrConflict, hold.ID)
	}
	payout := &payment.Payout{
		TutorProfileID: hold.TutorProfileID,
		EscrowHoldID:   hold.ID,
		Amount:         hold.Amount,
		Currency:       order.Currency,
		Status:         payment.PayoutPending,
	}
	if err := uow.Payouts().Create(ctx, payout); err != nil {
		return nil, err
	}

	_ = s.audit.LogStateChange(ctx, actorID, identity.AuditPayout, "escrow_hold",
		&hold.ID, map[string]any{"status": payment.EscrowHeld}, map[string]any{
			"status": payment.EscrowReleased, "mode": mode, "payout_id": payout.ID,
		}, reqID, traceID)

	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}
	return payout, nil
}

// RefundOrder — admin refund of an entire order: refunds every escrow hold
// attached to the order, marks the order REFUNDED, and refunds the money at
// the payment gateway. Ordering is deliberate (refund certification):
//  1. state checks first — an already-refunded order or a hold already
//     RELEASED to a tutor payout can never reach the gateway (no double or
//     over-refund);
//  2. all DB mutations inside the unit of work;
//  3. the gateway refund LAST, immediately before commit — a gateway failure
//     rolls everything back, so the books never say REFUNDED unless the
//     gateway accepted the refund.
func (s *PaymentService) RefundOrder(ctx context.Context, orderID uuid.UUID, actorID *uuid.UUID, reason string) error {
	// YK-006 fail-closed: refunds must be explicitly enabled
	// (PAYMENT_REFUNDS_ENABLED=true in production).
	if !s.refundsEnabled {
		return fmt.Errorf("%w: refunds disabled in this environment (no certified gateway refund flow)", domain.ErrForbidden)
	}
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return err
	}
	defer uow.Rollback()
	order, err := uow.Orders().GetByID(ctx, orderID)
	if err != nil {
		return err
	}
	if order.Status == payment.OrderRefunded {
		return fmt.Errorf("%w: order already refunded", domain.ErrConflict)
	}
	holds, err := uow.Escrow().GetByOrderID(ctx, orderID)
	if err != nil {
		return err
	}
	for _, h := range holds {
		if h.Status == payment.EscrowReleased {
			return fmt.Errorf("%w: escrow hold %s was already released for tutor payout — a full-order refund would over-refund; use the partial dispute refund instead",
				domain.ErrConflict, h.ID)
		}
	}

	// Gateway refund after all state checks, before any book mutation: an
	// already-refunded order or released hold can never reach the gateway,
	// and a gateway failure leaves the books untouched.
	//
	// M3: the money goes back through exactly ONE channel per payment. A
	// payment refunded at the gateway is NOT also credited to the wallet
	// (that was a double liability: card refund + spendable wallet credit).
	// Only payments with no gateway to refund through (manual / bank
	// transfer confirmations) are returned as wallet credit.
	var refundedRefs []string
	gatewayRefunded := map[uuid.UUID]bool{} // payment id → refunded at the gateway
	pays, err := uow.Payments().GetByOrderID(ctx, orderID)
	if err != nil {
		return err
	}
	for i := range pays {
		p := pays[i]
		if p.Status != payment.PaymentSuccess || p.ProviderReference == nil || p.Amount <= 0 {
			continue
		}
		if provider, ok := s.providers[p.Provider]; ok {
			if rerr := provider.Refund(*p.ProviderReference, p.Amount); rerr != nil {
				s.logRefundReconcile(orderID, refundedRefs, rerr)
				return fmt.Errorf("gateway refund: %w", rerr)
			}
			refundedRefs = append(refundedRefs, *p.ProviderReference)
			gatewayRefunded[p.ID] = true
		}
	}

	fail := func(err error) error {
		s.logRefundReconcile(orderID, refundedRefs, err)
		return err
	}
	settledViaHold := map[uuid.UUID]bool{} // payment id → returned via its escrow hold
	for _, h := range holds {
		if h.Status != payment.EscrowHeld {
			continue
		}
		if err := s.refundEscrowInUOW(ctx, uow, h.ID, actorID, reason, !gatewayRefunded[h.PaymentID]); err != nil {
			return fail(err)
		}
		settledViaHold[h.PaymentID] = true
	}
	// Successful payments that were neither refunded at a gateway nor backed
	// by a hold (e.g. a manual payment for a cohort that had no tutor): the
	// money is returned as wallet credit, journaled + idempotent per payment.
	for i := range pays {
		p := pays[i]
		if p.Status != payment.PaymentSuccess {
			continue
		}
		if !gatewayRefunded[p.ID] && !settledViaHold[p.ID] && p.Amount > 0 {
			if err := s.creditRefundToWallet(ctx, uow, order, p.Amount, payment.WalletLedgerEntry{
				RefType: "ORDER_REFUND", RefID: &p.ID,
				IdempotencyKey: "payment_refund:" + p.ID.String(),
			}); err != nil {
				return fail(err)
			}
		}
		// The attempt is no longer a live SUCCESS: a repeated refund can never
		// reach the gateway for it again.
		if err := uow.Payments().UpdateStatus(ctx, p.ID, payment.PaymentRefunded, p.PaidAt); err != nil {
			return fail(err)
		}
	}
	if err := uow.Orders().UpdateStatus(ctx, orderID, payment.OrderRefunded); err != nil {
		return fail(err)
	}
	// H1: revoke what the order bought on EVERY refund — this used to live
	// only in the escrow path, so refunding an order that had no hold left
	// the enrolment CONFIRMED (and the seat taken) after the money went back.
	if err := s.reverseOrderEntitlements(ctx, uow, order); err != nil {
		return fail(err)
	}
	if err := uow.Commit(ctx); err != nil {
		s.logRefundReconcile(orderID, refundedRefs, err)
		return err
	}
	_ = s.audit.LogStateChange(ctx, actorID, identity.AuditUpdate, "order",
		&orderID, nil, map[string]any{"event": "refund", "reason": reason, "gateway_refs": refundedRefs}, nil, nil)
	return nil
}

// logRefundReconcile — the gateway already accepted a refund but our books
// failed to record it. Surface loudly for manual reconciliation.
func (s *PaymentService) logRefundReconcile(orderID uuid.UUID, refs []string, err error) {
	if len(refs) == 0 {
		return
	}
	slog.Error("CRITICAL: gateway refund succeeded but book update failed — manual reconciliation required",
		"order_id", orderID, "gateway_refs", refs, "error", err)
}

// RefundEscrow — dispute/refund path: escrow → REFUNDED, parent wallet
// credited, order + enrollment → REFUNDED (Tuteria dispute-hold parity).
func (s *PaymentService) RefundEscrow(ctx context.Context, escrowHoldID uuid.UUID,
	actorID *uuid.UUID, reason string, reqID, traceID *string) error {

	// YK-006 fail-closed (same guard as RefundOrder).
	if !s.refundsEnabled {
		return fmt.Errorf("%w: refunds disabled in this environment (no certified gateway refund flow)", domain.ErrForbidden)
	}
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return err
	}
	defer uow.Rollback()
	hold, err := uow.Escrow().GetByID(ctx, escrowHoldID)
	if err != nil {
		return err
	}
	if hold.Status != payment.EscrowHeld {
		return fmt.Errorf("%w: escrow hold %s is %s (not HELD)", domain.ErrConflict, hold.ID, hold.Status)
	}
	// Gateway partial refund of exactly this hold's amount, after the state
	// check and before the book mutations: a gateway failure leaves the
	// wallet and statuses untouched.
	var gatewayRefs []string
	var refundedPayment *payment.Payment
	if p, perr := uow.Payments().GetByID(ctx, hold.PaymentID); perr == nil &&
		p.Status == payment.PaymentSuccess && p.ProviderReference != nil {
		refundedPayment = p
		if provider, ok := s.providers[p.Provider]; ok {
			if rerr := provider.Refund(*p.ProviderReference, hold.Amount); rerr != nil {
				return fmt.Errorf("gateway refund: %w", rerr)
			}
			gatewayRefs = append(gatewayRefs, *p.ProviderReference)
		}
	}
	// M3: wallet credit only when the money did NOT go back via the gateway.
	if err := s.refundEscrowInUOW(ctx, uow, escrowHoldID, actorID, reason, len(gatewayRefs) == 0); err != nil {
		s.logRefundReconcile(hold.OrderID, gatewayRefs, err)
		return err
	}
	// A fully refunded payment is no longer a live SUCCESS (blocks a second
	// gateway refund of the same charge via RefundOrder).
	if refundedPayment != nil && payment_provider.ToMinorUnits(hold.Amount) >= payment_provider.ToMinorUnits(refundedPayment.Amount) {
		if err := uow.Payments().UpdateStatus(ctx, refundedPayment.ID, payment.PaymentRefunded, refundedPayment.PaidAt); err != nil {
			s.logRefundReconcile(hold.OrderID, gatewayRefs, err)
			return err
		}
	}
	if err := uow.Commit(ctx); err != nil {
		s.logRefundReconcile(hold.OrderID, gatewayRefs, err)
		return err
	}
	return nil
}

// refundEscrowInUOW — the shared escrow-refund core (hold status, optional
// wallet credit, order status, entitlement reversal) inside an open unit of
// work. creditWallet must be false when the hold's payment was refunded at
// the gateway (M3: one refund channel per payment, never both).
func (s *PaymentService) refundEscrowInUOW(ctx context.Context, uow repository.UnitOfWork,
	escrowHoldID uuid.UUID, actorID *uuid.UUID, reason string, creditWallet bool) error {

	hold, err := uow.Escrow().GetByID(ctx, escrowHoldID)
	if err != nil {
		return err
	}
	if hold.Status != payment.EscrowHeld {
		return fmt.Errorf("%w: escrow hold %s is %s (not HELD)", domain.ErrConflict, hold.ID, hold.Status)
	}
	order, err := uow.Orders().GetByID(ctx, hold.OrderID)
	if err != nil {
		return err
	}

	now := s.Clock().UTC()
	// YK-007: atomic compare-and-set — a concurrent release/refund of the same
	// hold must not both credit the wallet / mark refunded.
	refunded, err := uow.Escrow().ReleaseIfHeld(ctx, hold.ID, payment.EscrowRefunded, &now, &reason)
	if err != nil {
		return err
	}
	if !refunded {
		return fmt.Errorf("%w: escrow hold %s was concurrently released/refunded", domain.ErrConflict, hold.ID)
	}
	// Journaled + idempotent: the ledger row and balance change are one
	// atomic step, and the hold-scoped key makes a replayed refund credit
	// impossible even under a retried settlement.
	walletCredited := 0.0
	if creditWallet {
		if err := s.creditRefundToWallet(ctx, uow, order, hold.Amount, payment.WalletLedgerEntry{
			RefType: "ESCROW_REFUND", RefID: &hold.ID,
			IdempotencyKey: "escrow_refund:" + hold.ID.String(),
		}); err != nil {
			return err
		}
		walletCredited = hold.Amount
	}
	if err := uow.Orders().UpdateStatus(ctx, order.ID, payment.OrderRefunded); err != nil {
		return err
	}
	if err := s.reverseOrderEntitlements(ctx, uow, order); err != nil {
		return err
	}

	_ = s.audit.LogStateChange(ctx, actorID, identity.AuditPayment, "escrow_hold",
		&hold.ID, map[string]any{"status": payment.EscrowHeld}, map[string]any{
			"status": payment.EscrowRefunded, "reason": reason, "wallet_credited": walletCredited,
			"gateway_refunded": !creditWallet,
		}, nil, nil)

	// The caller owns the unit of work and commits.
	return nil
}

// creditRefundToWallet — returns refunded money as wallet credit (only used
// when there is no gateway to refund through). Ensures the wallet exists.
func (s *PaymentService) creditRefundToWallet(ctx context.Context, uow repository.UnitOfWork,
	order *payment.Order, amount float64, entry payment.WalletLedgerEntry) error {
	if _, err := uow.Wallets().GetOrCreate(ctx, order.ParentUserID, order.Currency); err != nil {
		return err
	}
	return uow.Wallets().CreditEntry(ctx, order.ParentUserID, amount, entry)
}

// reverseOrderEntitlements — the single place a refunded order loses what it
// bought (H1/M3). Shared by every refund path so no path can refund the money
// and leave the access behind. Idempotent: each step checks current state.
//
//   - COHORT: the enrolment becomes REFUNDED and, if it was still occupying a
//     seat (PENDING/CONFIRMED), cohorts.enrolled_count is decremented under
//     the cohort row lock with a floor at 0 — previously the seat leaked
//     forever and a full cohort stayed "full" after refunds.
//   - PRIVATE_PACKAGE: the package is CANCELLED.
//   - PLUS_SUBSCRIPTION: the buyer's active subscription for that plan is
//     cancelled (subscriptions are not linked to an order, so this matches on
//     user + plan code).
func (s *PaymentService) reverseOrderEntitlements(ctx context.Context, uow repository.UnitOfWork, order *payment.Order) error {
	items, err := uow.Orders().ListItems(ctx, order.ID)
	if err != nil {
		return err
	}
	for _, it := range items {
		switch it.ItemType {
		case "COHORT":
			if order.StudentID == nil {
				continue
			}
			enrollment, err := uow.Enrollments().GetByCohortAndStudent(ctx, it.ReferenceID, *order.StudentID)
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				return err
			}
			// Only reverse the enrolment this order created; a re-booking
			// under a newer order must not be revoked by an old refund.
			if enrollment.OrderID != nil && *enrollment.OrderID != order.ID {
				continue
			}
			heldSeat := enrollment.Status == booking.EnrollmentConfirmed || enrollment.Status == booking.EnrollmentPending
			if enrollment.Status != booking.EnrollmentRefunded {
				if err := uow.Enrollments().UpdateStatus(ctx, enrollment.ID, booking.EnrollmentRefunded); err != nil {
					return err
				}
			}
			if heldSeat {
				cohort, err := uow.Cohorts().GetByIDForUpdate(ctx, it.ReferenceID)
				if err != nil {
					if errors.Is(err, domain.ErrNotFound) {
						continue
					}
					return err
				}
				if cohort.EnrolledCount > 0 { // floor at 0
					if err := uow.Cohorts().IncrementEnrolledCount(ctx, cohort.ID, -1); err != nil && !errors.Is(err, domain.ErrNotFound) {
						return err
					}
				}
			}
		case "PRIVATE_PACKAGE":
			pkg, err := uow.PrivatePackages().GetByID(ctx, it.ReferenceID)
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				return err
			}
			if pkg.Status != booking.PrivatePackageCancelled {
				if err := uow.PrivatePackages().UpdateStatus(ctx, pkg.ID, booking.PrivatePackageCancelled); err != nil {
					return err
				}
			}
		case "PLUS_SUBSCRIPTION":
			plan, err := uow.Plus().GetPlanByID(ctx, it.ReferenceID)
			if err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				return err
			}
			sub, err := uow.Plus().GetActiveByUser(ctx, order.ParentUserID, s.Clock().UTC())
			if err != nil || sub == nil {
				if err == nil || errors.Is(err, domain.ErrNotFound) {
					continue
				}
				return err
			}
			if sub.PlanCode != plan.Code {
				continue
			}
			if err := uow.Plus().Cancel(ctx, sub.ID); err != nil {
				return err
			}
			_ = s.audit.LogStateChange(ctx, nil, identity.AuditPayment, "plus_subscription",
				&sub.ID, nil, map[string]any{"plan": plan.Code, "action": "refund_cancel", "order_id": order.ID.String()},
				nil, nil)
		}
	}
	return nil
}

// ExpireStaleHolds — cron: auto-release every HELD hold whose release_at has
// passed (Tuteria 3-day auto-release parity). Idempotent per hold.
func (s *PaymentService) ExpireStaleHolds(ctx context.Context, limit int) (int, error) {
	if s.escrowRead == nil {
		return 0, nil
	}
	stale, err := s.escrowRead.ListStaleHeld(ctx, s.Clock().UTC(), limit)
	if err != nil {
		return 0, err
	}
	released := 0
	for _, hold := range stale {
		_, err := s.ReleaseEscrow(ctx, hold.ID, ReleaseAutoExpire, nil, nil, nil)
		if err != nil {
			continue // next cron tick retries
		}
		released++
	}
	return released, nil
}

// ReferralQualifier — called when an order becomes PAID (referral rewards).
type ReferralQualifier interface {
	QualifyOnOrderPaid(ctx context.Context, userID, orderID uuid.UUID) error
}

// ConfirmManualPayment — admin-confirmed payment (manual/bank transfer path).
// Routes through the SAME settleSuccessInUOW used by webhooks and verify, so
// every settlement surface shares one exactly-once guard: exactly one of
// {webhook, verify, manual confirm} can win the order's PENDING→PAID CAS and
// the rest report the existing settlement (no duplicate escrow holds, no
// double Plus/enrollment side effects). Manual confirms also activate
// PLUS_SUBSCRIPTION items — a gap the old hand-rolled path missed.
func (s *PaymentService) ConfirmManualPayment(ctx context.Context, adminID, orderID uuid.UUID, note *string) (*payment.Payment, error) {
	uow, err := s.uows.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer uow.Rollback()

	order, err := uow.Orders().GetByID(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if order.Status == payment.OrderPaid {
		// Idempotent: already paid — return the settled payment (never a
		// leftover FAILED/PENDING attempt row).
		payments, err := uow.Payments().GetByOrderID(ctx, orderID)
		if err != nil {
			return nil, err
		}
		if pay := firstSuccessfulPayment(payments); pay != nil {
			return pay, nil
		}
		if len(payments) > 0 {
			return &payments[0], nil
		}
	}

	now := s.Clock().UTC()
	ref := fmt.Sprintf("MANUAL-%s-%s", order.OrderNumber, uuid.NewString()[:8])
	// metadata is a jsonb column — store valid JSON.
	metaBytes, _ := json.Marshal(map[string]string{"type": "manual", "note": noteOr(note, "admin confirmation")})
	meta := string(metaBytes)
	p := &payment.Payment{
		OrderID:           order.ID,
		Provider:          payment.ProviderManual,
		ProviderReference: &ref,
		Amount:            order.TotalAmount,
		Currency:          order.Currency,
		Status:            payment.PaymentPending, // flipped to SUCCESS inside settlement (CAS-winner only)
		Metadata:          &meta,
	}
	if err := uow.Payments().Create(ctx, p); err != nil {
		return nil, err
	}
	cohortID, settled, err := s.settleSuccessInUOW(ctx, uow, p, order, now)
	if err != nil {
		return nil, err
	}
	if !settled {
		// A concurrent webhook/confirm settled the order first: keep exactly
		// one settlement — void this placeholder attempt and return the
		// winner's payment (idempotent admin UX).
		if err := uow.Payments().UpdateStatus(ctx, p.ID, payment.PaymentFailed, nil); err != nil {
			return nil, err
		}
		payments, err := uow.Payments().GetByOrderID(ctx, orderID)
		if err != nil {
			return nil, err
		}
		if pay := firstSuccessfulPayment(payments); pay != nil {
			if err := uow.Commit(ctx); err != nil {
				return nil, err
			}
			return pay, nil
		}
		_ = uow.Commit(ctx) // persist the placeholder → FAILED
		return nil, fmt.Errorf("%w: order settled concurrently but no successful payment row found", domain.ErrConflict)
	}
	p.Status = payment.PaymentSuccess
	p.PaidAt = &now

	_ = s.audit.LogStateChange(ctx, &adminID, identity.AuditPayment, "payment",
		&p.ID, map[string]any{"status": payment.PaymentPending}, map[string]any{
			"status": payment.PaymentSuccess, "manual": true, "note": noteOr(note, "admin confirmation"),
		}, nil, nil)
	if err := uow.Commit(ctx); err != nil {
		return nil, err
	}
	s.emailReceipt(ctx, order)
	s.whatsappConfirmation(ctx, order)
	if cohortID != uuid.Nil {
		s.markLeadConverted(ctx, order.ParentUserID, cohortID)
	}
	return p, nil
}

func noteOr(note *string, fallback string) string {
	if note != nil && *note != "" {
		return *note
	}
	return fallback
}

// firstSuccessfulPayment — picks the settled (SUCCESS) row out of an order's
// payment attempts (a PENDING/FAILED attempt may sort first, in memory or by
// created_at). Returns nil when no attempt has succeeded.
func firstSuccessfulPayment(payments []payment.Payment) *payment.Payment {
	for i := range payments {
		if payments[i].Status == payment.PaymentSuccess {
			return &payments[i]
		}
	}
	return nil
}
