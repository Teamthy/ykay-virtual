package httpapi

import (
	"net/http"
	"os"
	"strings"

	"ykay-virtual/internal/domain/payment"
	"ykay-virtual/internal/service"
	"ykay-virtual/pkg"

	"github.com/google/uuid"
)

// PaymentHandler — POST /api/v1/payments/initiate, POST /payments/webhooks/{provider}.
// The webhook route is idempotent (UNIQUE provider_reference) and signature-
// verified; the client redirect is never trusted.

type PaymentHandler struct {
	svc     *service.PaymentService
	secrets map[payment.PaymentProvider]string
	siteURL string
}

func NewPaymentHandler(svc *service.PaymentService, secrets map[payment.PaymentProvider]string, siteURL string) *PaymentHandler {
	return &PaymentHandler{svc: svc, secrets: secrets, siteURL: siteURL}
}

type initiatePaymentRequest struct {
	OrderID     string `json:"order_id"`
	Provider    string `json:"provider"` // PAYSTACK | FLUTTERWAVE
	Email       string `json:"email"`
	CallbackURL string `json:"callback_url,omitempty"`
}

type initiatePaymentResponse struct {
	PaymentID   string  `json:"payment_id"`
	OrderNumber string  `json:"order_number"`
	Provider    string  `json:"provider"`
	ProviderRef string  `json:"provider_reference"`
	Amount      float64 `json:"amount"`
	Currency    string  `json:"currency"`
	PaymentLink string  `json:"payment_link"`
	Status      string  `json:"status"`
}

func (h *PaymentHandler) Initiate(w http.ResponseWriter, r *http.Request) {
	// YK-010: require an authenticated actor (payment initiation is an
	// account-scoped operation; never anonymous).
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	var req initiatePaymentRequest
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	orderID, err := uuid.Parse(req.OrderID)
	if err != nil {
		WriteAppError(w, pkg.BadRequest("order_id must be a valid UUID", nil))
		return
	}
	provider := payment.PaymentProvider(strings.ToUpper(req.Provider))
	if provider != payment.ProviderPaystack && provider != payment.ProviderFlutterwave {
		WriteAppError(w, pkg.BadRequest("provider must be PAYSTACK or FLUTTERWAVE", nil))
		return
	}
	if !pkg.ValidateEmail(req.Email) {
		WriteAppError(w, pkg.BadRequest("a valid email is required", nil))
		return
	}
	// YK-010: callback_url must be empty or a same-origin relative path —
	// never an arbitrary absolute URL (open-redirect / payment-confusion).
	cb := strings.TrimSpace(req.CallbackURL)
	if cb != "" {
		if strings.Contains(cb, "://") || !strings.HasPrefix(cb, "/") || strings.HasPrefix(cb, "//") {
			WriteAppError(w, pkg.BadRequest("callback_url must be a relative path", nil))
			return
		}
	} else {
		// Default: send the payer back to the in-app receipt, which polls the
		// webhook-confirmed order status.
		cb = "/receipts/" + orderID.String()
	}
	// Resolve against the trusted site origin; the gateway needs an absolute
	// URL. No SITE_URL (bare dev) → no callback, gateway default applies.
	resolvedCallback := ""
	if base := strings.TrimRight(h.siteURL, "/"); base != "" {
		resolvedCallback = base + cb
	}
	reqID := requestIDString(r)
	res, err := h.svc.InitiatePayment(r.Context(), service.InitiatePaymentInput{
		OrderID:     orderID,
		Provider:    provider,
		PayerEmail:  req.Email,
		CallbackURL: resolvedCallback,
		ActorUserID: actor.UserID,
		RequestID:   &reqID,
		TraceID:     &reqID,
	})
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusCreated, initiatePaymentResponse{
		PaymentID:   res.Payment.ID.String(),
		Provider:    string(provider),
		ProviderRef: *res.Payment.ProviderReference,
		Amount:      res.Payment.Amount,
		Currency:    res.Payment.Currency,
		PaymentLink: res.PaymentLink,
		Status:      string(res.Payment.Status),
	}, nil)
}

// Webhook — idempotent delivery endpoint. Always 200 for already-processed
// references; 400 for signature failures (so providers retry/flag).
func (h *PaymentHandler) Webhook(w http.ResponseWriter, r *http.Request) {
	provider := payment.PaymentProvider(strings.ToUpper(r.PathValue("provider")))
	secret, ok := h.secrets[provider]
	if !ok {
		WriteAppError(w, pkg.BadRequest("unsupported provider", nil))
		return
	}

	payload := make([]byte, 0, 64*1024)
	buf := make([]byte, 16*1024)
	for {
		n, err := r.Body.Read(buf)
		payload = append(payload, buf[:n]...)
		if err != nil {
			break
		}
		if len(payload) > 2*1024*1024 {
			WriteAppError(w, pkg.BadRequest("payload too large", nil))
			return
		}
	}

	// Each provider authenticates differently — read ITS header only, so a
	// header meant for one provider can never be evaluated by the other.
	var signature string
	switch provider {
	case payment.ProviderFlutterwave:
		// Flutterwave echoes the dashboard "Secret hash" in verif-hash; the
		// provider compares it (constant-time) with the configured hash.
		signature = r.Header.Get("verif-hash")
		secret = flutterwaveWebhookHash(secret)
	default:
		// Paystack: HMAC-SHA512 of the raw body.
		signature = r.Header.Get("X-Paystack-Signature")
	}

	res, err := h.svc.ProcessWebhook(r.Context(), provider, payload, signature, secret)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, res, nil)
}

// flutterwaveWebhookHash — the value Flutterwave's `verif-hash` header must
// equal. Flutterwave's "Secret hash" is a value the merchant chooses in the
// dashboard, distinct from the API secret key; set it in
// FLUTTERWAVE_SECRET_HASH (alias FLUTTERWAVE_WEBHOOK_HASH). When neither is
// set we fall back to the configured Flutterwave secret, which keeps
// deployments that entered the same value in the dashboard working.
func flutterwaveWebhookHash(configuredSecret string) string {
	for _, k := range []string{"FLUTTERWAVE_SECRET_HASH", "FLUTTERWAVE_WEBHOOK_HASH"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return configuredSecret
}

// VerifyOrder — POST /me/orders/{orderId}/verify (F-3).
// The payer (back from the gateway) or an admin asks the API to check the
// order against the gateway directly and settle it through the same path as
// the webhook. Kills "waiting for confirmation" limbo when a webhook is
// delayed or lost. Idempotent and owner-scoped.
func (h *PaymentHandler) VerifyOrder(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	orderID, err := uuid.Parse(r.PathValue("orderId"))
	if err != nil {
		WriteAppError(w, pkg.BadRequest("orderId must be a valid UUID", nil))
		return
	}
	res, err := h.svc.VerifyOrder(r.Context(), service.VerifyOrderInput{
		OrderID:     orderID,
		ActorUserID: actor.UserID,
		IsAdmin:     actor.IsAdmin,
	})
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, res, nil)
}
