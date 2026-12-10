package payment_provider

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M10 (supersedes YK-012): Flutterwave authenticates webhooks by echoing the
// dashboard "Secret hash" in the `verif-hash` header — it never sends a body
// HMAC. With the static compare removed, every genuine Flutterwave webhook
// was rejected (400) and no Flutterwave payment could settle by webhook. The
// compare is back: constant-time, and never against an empty secret.
func TestFlutterwaveVerify_VerifHashMatchesConfiguredSecretHash(t *testing.T) {
	p := NewFlutterwave("FLWSECK-api-key")
	body := []byte(`{"event":"charge.completed"}`)

	if !p.VerifyWebhookSignature(body, "my-secret-hash", "my-secret-hash") {
		t.Fatal("verif-hash equal to the configured secret hash must be accepted")
	}
	if p.VerifyWebhookSignature(body, "my-secret-hasH", "my-secret-hash") {
		t.Fatal("a different verif-hash must reject")
	}
	if p.VerifyWebhookSignature(body, "my-secret-hash-and-more", "my-secret-hash") {
		t.Fatal("a longer verif-hash must reject")
	}
	// No configured hash ⇒ nothing can authenticate (an empty header must
	// never equal an empty secret).
	if p.VerifyWebhookSignature(body, "", "") || p.VerifyWebhookSignature(body, "x", "") {
		t.Fatal("empty secret must reject")
	}
	if p.VerifyWebhookSignature([]byte(`{}`), "wrong", "whsec-test") {
		t.Fatal("wrong secret must reject")
	}
	// An empty signature must never verify, even with a valid secret.
	if p.VerifyWebhookSignature(body, "", "whsec-test") {
		t.Fatal("empty signature must reject")
	}
}

func TestFlutterwaveVerify_HMAC(t *testing.T) {
	secret := "whsec-test"
	body := []byte(`{"event":"charge.completed"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))
	p := NewFlutterwave(secret)
	if !p.VerifyWebhookSignature(body, sig, secret) {
		t.Fatal("HMAC-SHA256 signature must accept")
	}
}

func TestPaystackVerify_HMAC(t *testing.T) {
	p := NewPaystack("sk")
	if p.VerifyWebhookSignature([]byte(`{}`), "nope", "sk") {
		t.Fatal("invalid paystack sig must reject")
	}
}

func TestPaystackInitialize_SendsCallbackURL(t *testing.T) {
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": true,
			"data":   map[string]any{"authorization_url": "https://checkout.paystack.com/x"},
		})
	}))
	defer ts.Close()

	p := &PaystackProvider{Secret: "sk_test", BaseURL: ts.URL, HTTPClient: ts.Client()}
	link, err := p.CreatePaymentLinkWithCallback(1000, "NGN", "REF-1", "a@b.com", "https://app.example.com/receipts/abc")
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if link != "https://checkout.paystack.com/x" {
		t.Fatalf("unexpected link %q", link)
	}
	if got["callback_url"] != "https://app.example.com/receipts/abc" {
		t.Fatalf("callback_url not forwarded, body: %v", got)
	}
	if got["amount"] != float64(100000) {
		t.Fatalf("amount must be in kobo, got %v", got["amount"])
	}
}

func TestFlutterwaveCreatePayment_UsesCallbackAsRedirect(t *testing.T) {
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"link": "https://checkout.flutterwave.com/x"},
		})
	}))
	defer ts.Close()

	p := &FlutterwaveProvider{Secret: "FLWSECK-test", BaseURL: ts.URL, HTTPClient: ts.Client()}
	if _, err := p.CreatePaymentLinkWithCallback(1000, "NGN", "REF-2", "a@b.com", "https://app.example.com/receipts/xyz"); err != nil {
		t.Fatalf("create payment: %v", err)
	}
	if got["redirect_url"] != "https://app.example.com/receipts/xyz" {
		t.Fatalf("redirect_url not forwarded, body: %v", got)
	}
}

func TestPaystackVerifyTransaction_ConvertsKoboAndReportsStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("verify must be GET, got %s", r.Method)
		}
		if !strings.HasPrefix(r.URL.Path, "/transaction/verify/") {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Fatalf("missing bearer secret")
		}
		if ref := strings.TrimPrefix(r.URL.Path, "/transaction/verify/"); ref != "NUV-VRF-PS" {
			t.Fatalf("reference not path-escaped into URL: %q", ref)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": true,
			"data": map[string]any{
				"reference": "NUV-VRF-PS",
				"status":    "success",
				"amount":    7_500_000, // kobo
				"currency":  "NGN",
			},
		})
	}))
	defer ts.Close()

	p := &PaystackProvider{Secret: "sk-test", BaseURL: ts.URL, HTTPClient: ts.Client()}
	res, err := p.VerifyTransaction("NUV-VRF-PS")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !res.IsSuccess() {
		t.Fatalf("expected success, got %q", res.Status)
	}
	if res.Amount != 75000 {
		t.Fatalf("kobo → major conversion failed: %v", res.Amount)
	}
	if res.Currency != "NGN" {
		t.Fatalf("currency: %q", res.Currency)
	}
}

func TestPaystackVerifyTransaction_UnconfiguredReportsPending(t *testing.T) {
	p := NewPaystack("")
	res, err := p.VerifyTransaction("whatever")
	if err != nil {
		t.Fatalf("unconfigured verify must not error: %v", err)
	}
	if res.IsSuccess() {
		t.Fatal("unconfigured gateway must NEVER report success (would settle unpaid orders)")
	}
}

func TestFlutterwaveVerifyTransaction_ReportsMajorUnits(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tx_ref") != "NUV-VRF-FLW" {
			t.Fatalf("tx_ref not forwarded: %q", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"tx_ref":   "NUV-VRF-FLW",
				"status":   "successful",
				"amount":   75000, // already major units
				"currency": "NGN",
			},
		})
	}))
	defer ts.Close()

	p := &FlutterwaveProvider{Secret: "FLWSECK-test", BaseURL: ts.URL, HTTPClient: ts.Client()}
	res, err := p.VerifyTransaction("NUV-VRF-FLW")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !res.IsSuccess() {
		t.Fatalf("flutterwave 'successful' must count as success, got %q", res.Status)
	}
	if res.Amount != 75000 {
		t.Fatalf("flutterwave amounts are major units — no conversion: %v", res.Amount)
	}
}

// M10: HMAC with an empty key is computable by anyone — an unconfigured
// Paystack secret must reject every webhook, even a "correctly signed" one.
func TestPaystackVerify_EmptySecretRejected(t *testing.T) {
	p := NewPaystack("")
	body := []byte(`{"event":"charge.success","data":{"reference":"R1","amount":100}}`)
	mac := hmac.New(sha512.New, []byte(""))
	mac.Write(body)
	forged := hex.EncodeToString(mac.Sum(nil))
	if p.VerifyWebhookSignature(body, forged, "") {
		t.Fatal("empty secret must never verify")
	}
	if p.VerifyWebhookSignature(body, "", "real-secret") {
		t.Fatal("empty signature must never verify")
	}
	// Sanity: the real thing still verifies.
	mac = hmac.New(sha512.New, []byte("real-secret"))
	mac.Write(body)
	if !p.VerifyWebhookSignature(body, hex.EncodeToString(mac.Sum(nil)), "real-secret") {
		t.Fatal("valid HMAC-SHA512 must verify")
	}
}

// H3: the kobo amount sent to Paystack is rounded, not truncated.
func TestPaystackInitialize_SendsRoundedKobo(t *testing.T) {
	for _, c := range []struct {
		amount float64
		kobo   float64
	}{{8192.22, 819222}, {0.29, 29}, {1.15, 115}, {19.99, 1999}} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &got)
			_, _ = w.Write([]byte(`{"status":true,"data":{"authorization_url":"https://x/y"}}`))
		}))
		p := NewPaystack("sk_live_x")
		p.BaseURL = srv.URL
		if _, err := p.CreatePaymentLink(c.amount, "NGN", "REF", "a@b.c"); err != nil {
			t.Fatalf("initialize: %v", err)
		}
		if got["amount"] != c.kobo {
			t.Errorf("amount %v sent as %v kobo, want %v", c.amount, got["amount"], c.kobo)
		}
		got = nil
		if err := p.Refund("REF", c.amount); err != nil {
			t.Fatalf("refund: %v", err)
		}
		if got["amount"] != c.kobo {
			t.Errorf("refund %v sent as %v kobo, want %v", c.amount, got["amount"], c.kobo)
		}
		srv.Close()
	}
}
