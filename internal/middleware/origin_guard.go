package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"ykay-virtual/pkg"
)

// OriginGuard is the CSRF defence for state-changing requests.
//
// The session cookie is SameSite=Lax, which stops cross-SITE form posts but
// not same-SITE ones: any other host under the same registrable domain (a
// sibling product, a marketing microsite, an XSS on one of them) can still
// submit a form to this API and the browser attaches the cookie. JSON
// handlers here do not require a JSON content type, so a text/plain form is
// enough to, for example, delete an account or change a payout bank.
//
// Browsers always send Origin on cross-origin unsafe requests (and on
// same-origin POSTs), and page script cannot forge it. So for POST / PUT /
// PATCH / DELETE:
//
//   - no Origin header  → allowed. Not a browser cross-origin request:
//     native apps, server-to-server callers and payment webhooks.
//   - Origin in the allow-list (ALLOWED_ORIGINS) or equal to this host → allowed.
//   - anything else, including "null" → 403.
//
// Sec-Fetch-Site is honoured as a second signal when present.
func OriginGuard(allowedOrigins string) func(http.Handler) http.Handler {
	allow := map[string]bool{}
	for _, o := range strings.Split(allowedOrigins, ",") {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			allow[strings.ToLower(o)] = true
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin == "" {
				// A browser that omits Origin still labels the request.
				if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
					rejectOrigin(w)
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if originAllowed(origin, allow, r) {
				next.ServeHTTP(w, r)
				return
			}
			rejectOrigin(w)
		})
	}
}

func originAllowed(origin string, allow map[string]bool, r *http.Request) bool {
	o := strings.ToLower(strings.TrimRight(origin, "/"))
	if allow[o] {
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false // "null", malformed
	}
	// Same-origin call straight to this API host.
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	// Same-origin call that arrived through the web app's own proxy, which
	// forwards the browser's Origin together with the host it was served on.
	if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" && strings.EqualFold(u.Host, fh) {
		// Only a proxy can set this pair; a browser cannot set
		// X-Forwarded-Host on a cross-origin request without a CORS
		// preflight, which the allow-list above already refuses.
		return true
	}
	return false
}

func rejectOrigin(w http.ResponseWriter) {
	pkg.WriteError(w, http.StatusForbidden, string(pkg.CodeForbidden),
		"cross-site request blocked", nil)
}
