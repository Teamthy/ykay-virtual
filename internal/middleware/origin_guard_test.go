package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOriginGuard(t *testing.T) {
	h := OriginGuard("https://virtual.example.com, http://localhost:3000")(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))

	cases := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{"GET from anywhere is untouched", "GET", map[string]string{"Origin": "https://evil.example.net"}, 204},
		{"allow-listed origin", "POST", map[string]string{"Origin": "https://virtual.example.com"}, 204},
		{"allow-listed origin, case/trailing slash", "POST", map[string]string{"Origin": "HTTPS://Virtual.Example.com/"}, 204},
		{"no Origin (native app, webhook, server)", "POST", nil, 204},
		{"same-site sibling subdomain is refused", "POST", map[string]string{"Origin": "https://blog.example.com"}, 403},
		{"cross-site is refused", "DELETE", map[string]string{"Origin": "https://evil.example.net"}, 403},
		{"null origin is refused", "POST", map[string]string{"Origin": "null"}, 403},
		{"same host as the API", "POST", map[string]string{"Origin": "https://api.example.com"}, 204},
		{"via web proxy: origin matches forwarded host", "PUT", map[string]string{"Origin": "https://preview-123.example.app", "X-Forwarded-Host": "preview-123.example.app"}, 204},
		{"via web proxy: foreign origin", "POST", map[string]string{"Origin": "https://blog.example.com", "X-Forwarded-Host": "virtual.example.com"}, 403},
		{"no Origin but browser says cross-site", "POST", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://api.example.com/api/v1/auth/me/delete", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestClientIP_TrustedHopsIgnoresForgedLeftmost(t *testing.T) {
	t.Setenv("TRUST_PROXY", "true")
	t.Setenv("TRUSTED_PROXY_HOPS", "1")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.9:4444"
	req.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.7")
	if got := clientIP(req); got != "203.0.113.7" {
		t.Fatalf("want the proxy-appended address, got %s", got)
	}
}

func TestClientIP_BFFSecretAuthenticatesForwardedAddress(t *testing.T) {
	t.Setenv("BFF_SHARED_SECRET", "0123456789abcdef0123")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.9:4444"
	req.Header.Set("X-BFF-Client-IP", "198.51.100.4")

	// Without the secret the header is ignored.
	if got := clientIP(req); got != "10.0.0.9" {
		t.Fatalf("unauthenticated X-BFF-Client-IP must be ignored, got %s", got)
	}
	req.Header.Set("X-BFF-Secret", "wrong-secret-wrong-secret")
	if got := clientIP(req); got != "10.0.0.9" {
		t.Fatalf("wrong secret must be ignored, got %s", got)
	}
	req.Header.Set("X-BFF-Secret", "0123456789abcdef0123")
	if got := clientIP(req); got != "198.51.100.4" {
		t.Fatalf("authenticated BFF address expected, got %s", got)
	}
	req.Header.Set("X-BFF-Client-IP", "not-an-ip")
	if got := clientIP(req); got != "10.0.0.9" {
		t.Fatalf("invalid forwarded value must be ignored, got %s", got)
	}
}
