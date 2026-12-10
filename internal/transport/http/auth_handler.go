package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"strings"

	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/middleware"
	"ykay-virtual/internal/service"
	"ykay-virtual/pkg"
)

// AuthHandler — register / login / logout / me with httpOnly-cookie sessions:
//   - POST /api/v1/auth/register   {email, password, roles[]}
//   - POST /api/v1/auth/login      {email, password} → Set-Cookie ykv_session
//   - POST /api/v1/auth/logout     (clears cookie, revokes session)
//   - GET  /api/v1/auth/me         current user + roles

type AuthHandler struct {
	svc     *service.AuthService
	cfg     middleware.CookieConfig
	siteURL string
	google  *service.GoogleAuthService
	college *service.CollegeAuthService
}

// WithCollege wires YKAY College federated login (YK-013). Optional: when
// unset, POST /auth/college/login answers 409 CONFLICT "not configured" (the
// same convention as the Google federated path) rather than failing opaquely
// against an unconfigured portal.
func (h *AuthHandler) WithCollege(c *service.CollegeAuthService) *AuthHandler {
	h.college = c
	return h
}

// CollegeLogin — POST /auth/college/login {token} — YKAY College federated
// login (YK-013).
//
// `token` is the caller's YKAY College session JWT (the ykay_session cookie
// value, or the Bearer token the College mobile app holds). It is verified
// server-to-server against the College portal, which remains the authority on
// whether that session is live; this endpoint then mints a normal YK Virtual
// session through the same startSession path as password and Google login.
//
// MFA is not re-challenged here: the College portal has already authenticated
// the person, and platform-admin roles are never granted automatically by this
// path (see service.MapCollegeRole), so the MFA-for-admins invariant is
// preserved rather than bypassed.
func (h *AuthHandler) CollegeLogin(w http.ResponseWriter, r *http.Request) {
	if h.college == nil || !h.college.Enabled() {
		WriteAppError(w, pkg.Conflict("YKAY College login is not configured on this deployment"))
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.college.ExchangeSession(r.Context(), req.Token, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	middleware.SetSessionCookie(w, r, h.cfg, token)
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"token": token,
		"user":  toUserResponse(user, roles),
		// Lets the client explain the account it just got, e.g. "your College
		// role does not carry staff access here yet".
		"provider": "ykay_college",
	}, nil)
}

// CollegeLoginConfig — GET /auth/college/config — tells the client whether
// federated login is available and where the College portal lives, so the UI
// can hide the button on deployments that have not enabled it. Public and
// secret-free by design.
func (h *AuthHandler) CollegeLoginConfig(w http.ResponseWriter, r *http.Request) {
	portal := os.Getenv("COLLEGE_PORTAL_URL")
	if portal == "" {
		portal = os.Getenv("COLLEGE_BASE_URL")
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"enabled":    h.college != nil && h.college.Enabled(),
		"portal_url": portal,
	}, nil)
}

// CollegeCredentials — POST /auth/college/credentials {email, password}
// Lets a Ykay College student type the same email+password they use on the
// College portal into the Virtual login form. The password is verified
// server-to-server against College; it is never stored here.
func (h *AuthHandler) CollegeCredentials(w http.ResponseWriter, r *http.Request) {
	if h.college == nil || !h.college.Enabled() {
		WriteAppError(w, pkg.Conflict("YKAY College login is not configured on this deployment"))
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.college.ExchangePassword(r.Context(), req.Email, req.Password, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	middleware.SetSessionCookie(w, r, h.cfg, token)
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"token":    token,
		"user":     toUserResponseFull(user, roles),
		"provider": "ykay_college",
	}, nil)
}

func NewAuthHandler(svc *service.AuthService, secureCookies bool, siteURL string, google *service.GoogleAuthService) *AuthHandler {
	return newAuthHandlerWithCookieDomain(svc, secureCookies, siteURL, "", google)
}

// NewAuthHandlerWithCookieDomain — like NewAuthHandler but also sets the
// session cookie's Domain. Pass the registrable custom domain (e.g.
// "virtual.ykaycollege.com"). Never use ".vercel.app": it is on the public suffix list
// and would be rejected or dangerously shared.
func NewAuthHandlerWithCookieDomain(svc *service.AuthService, secureCookies bool, siteURL, cookieDomain string, google *service.GoogleAuthService) *AuthHandler {
	return newAuthHandlerWithCookieDomain(svc, secureCookies, siteURL, cookieDomain, google)
}

func newAuthHandlerWithCookieDomain(svc *service.AuthService, secureCookies bool, siteURL, cookieDomain string, google *service.GoogleAuthService) *AuthHandler {
	if siteURL == "" {
		siteURL = "http://localhost:3000"
	}
	cfg := middleware.DefaultCookieConfig(secureCookies)
	cfg.Domain = cookieDomain
	return &AuthHandler{svc: svc, cfg: cfg, siteURL: siteURL, google: google}
}

type userResponse struct {
	ID                string   `json:"id"`
	Email             string   `json:"email"`
	FirstName         string   `json:"first_name,omitempty"`
	LastName          string   `json:"last_name,omitempty"`
	Phone             *string  `json:"phone,omitempty"`
	AvatarURL         *string  `json:"avatar_url,omitempty"`
	Bio               *string  `json:"bio,omitempty"`
	PreferredLanguage *string  `json:"preferred_language,omitempty"`
	Onboarded         bool     `json:"onboarded"`
	Status            string   `json:"status"`
	Timezone          string   `json:"timezone"`
	Roles             []string `json:"roles"`
	CreatedAt         string   `json:"created_at"`
}

func toUserResponse(u *identity.User, roles []string) userResponse {
	return userResponse{
		ID: u.ID.String(), Email: u.Email,
		FirstName: u.FirstName, LastName: u.LastName, Phone: u.Phone, AvatarURL: u.AvatarURL,
		Bio: u.Bio, PreferredLanguage: u.PreferredLanguage,
		Status: string(u.Status), Timezone: u.Timezone, Roles: roles,
		CreatedAt: u.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		Onboarded: u.OnboardedAt != nil,
	}
}

func toUserResponseFull(u *identity.User, roles []string) userResponse {
	return toUserResponse(u, roles)
}

// MarkOnboarded — completes the first-time wizard for the session user
// (idempotent). Wired to POST /auth/me/onboarded.
func (h *AuthHandler) MarkOnboarded(w http.ResponseWriter, r *http.Request) {
	actor := requireActor(w, r)
	if actor == nil {
		return
	}
	if err := h.svc.MarkOnboarded(r.Context(), actor.UserID); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"onboarded": true}, nil)
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req service.RegisterInput
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	user, err := h.svc.Register(r.Context(), req)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusCreated, toUserResponse(user, req.Roles), nil)
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email      string `json:"email"`
		Password   string `json:"password"`
		RememberMe *bool  `json:"remember_me"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	res, err := h.svc.Login(r.Context(), req.Email, req.Password, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	if res.MFARequired {
		// Admin MFA: no session issued yet - the admin must enter the emailed
		// code via /auth/mfa/confirm.
		pkg.WriteSuccess(w, http.StatusOK, map[string]any{
			"mfa_required": true,
			"email":        res.User.Email,
			"user":         toUserResponse(res.User, res.Roles),
		}, nil)
		return
	}
	middleware.SetSessionCookie(w, r, middleware.CookieForRemember(h.cfg, req.RememberMe), res.Token)
	pkg.WriteSuccess(w, http.StatusOK, toUserResponse(res.User, res.Roles), nil)
}

// ConfirmMFA — POST /auth/mfa/confirm — completes an admin login with the
// emailed second factor, then issues the session cookie.
func (h *AuthHandler) ConfirmMFA(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email      string `json:"email"`
		Code       string `json:"code"`
		RememberMe *bool  `json:"remember_me"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	res, err := h.svc.ConfirmMFA(r.Context(), req.Email, req.Code, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	middleware.SetSessionCookie(w, r, middleware.CookieForRemember(h.cfg, req.RememberMe), res.Token)
	pkg.WriteSuccess(w, http.StatusOK, toUserResponse(res.User, res.Roles), nil)
}

func (h *AuthHandler) RequestLoginCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if req.Email == "" {
		WriteAppError(w, pkg.BadRequest("email is required", nil))
		return
	}
	// Anti-enumeration: service always reports success for valid-looking emails.
	if err := h.svc.RequestLoginCode(r.Context(), req.Email); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"sent": true}, nil)
}

func (h *AuthHandler) ConfirmLoginCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.svc.ConfirmLoginCode(r.Context(), req.Email, req.Code, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	middleware.SetSessionCookie(w, r, h.cfg, token)
	pkg.WriteSuccess(w, http.StatusOK, toUserResponse(user, roles), nil)
}

func (h *AuthHandler) GoogleAuthURL(w http.ResponseWriter, r *http.Request) {
	fallback := ""
	if h.google != nil {
		fallback = h.google.RedirectURL()
	}
	h.googleAuthURLWithRedirect(w, r, webGoogleRedirect(r, fallback))
}

func (h *AuthHandler) GoogleCallback(w http.ResponseWriter, r *http.Request) {
	if h.google == nil || !h.google.Enabled() {
		WriteAppError(w, pkg.Conflict("google auth is not configured"))
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		WriteAppError(w, pkg.BadRequest("missing code or state", nil))
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.google.ExchangeCode(r.Context(), code, state, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	middleware.SetSessionCookie(w, r, h.cfg, token)
	pkg.WriteSuccess(w, http.StatusOK, toUserResponse(user, roles), nil)
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(h.cfg.Name); err == nil && cookie.Value != "" {
		_ = h.svc.Logout(r.Context(), hashToken(cookie.Value))
		middleware.InvalidateRawToken(cookie.Value) // G7.1: drop cached session
	}
	if raw := middleware.BearerToken(r); raw != "" {
		_ = h.svc.Logout(r.Context(), hashToken(raw))
		middleware.InvalidateRawToken(raw)
	}
	middleware.ClearSessionCookie(w, r, h.cfg)
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"logged_out": true}, nil)
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	// Try cookie then Bearer. A present-but-invalid cookie must not hide a
	// valid Bearer (Next BFF sends both; cookie-only 401 was the Google bounce).
	var lastErr error
	tried := false
	seen := map[string]struct{}{}
	try := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return false
		}
		if _, ok := seen[raw]; ok {
			return false
		}
		seen[raw] = struct{}{}
		tried = true
		user, roles, err := h.svc.Me(r.Context(), hashToken(raw))
		if err != nil {
			lastErr = err
			return false
		}
		pkg.WriteSuccess(w, http.StatusOK, toUserResponseFull(user, roles), nil)
		return true
	}
	if c, err := r.Cookie(h.cfg.Name); err == nil {
		if try(c.Value) {
			return
		}
	}
	if try(middleware.BearerToken(r)) {
		return
	}
	if !tried {
		pkg.WriteError(w, http.StatusUnauthorized, string(pkg.CodeUnauthorized), "not authenticated", nil)
		return
	}
	WriteAppError(w, lastErr)
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func clientIP(r *http.Request) string {
	// Only honour X-Forwarded-For when the edge is trusted (same contract as
	// the rate limiter). Otherwise a client can spoof IP on audit/login logs.
	if os.Getenv("TRUST_PROXY") == "true" {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// IPv6 literals come back bracketed from SplitHostPort ([::1]).
	return strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
}

// --- Email verification + password reset (Phase 8) ---

// SetRole — POST /auth/me/role {role} — sets the caller's primary role
// (stateful onboarding step 3). Requires a valid session.
func (h *AuthHandler) SetRole(w http.ResponseWriter, r *http.Request) {
	actor, ok := middleware.ActorFromContext(r.Context())
	if !ok {
		pkg.WriteError(w, http.StatusUnauthorized, string(pkg.CodeUnauthorized), "not authenticated", nil)
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if strings.TrimSpace(req.Role) == "" {
		WriteAppError(w, pkg.BadRequest("role is required", nil))
		return
	}
	roles, err := h.svc.SetPrimaryRole(r.Context(), actor.UserID, req.Role)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"roles": roles}, nil)
}

// ChangePassword — POST /auth/me/password {current_password, new_password}.
func (h *AuthHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := middleware.ActorFromContext(r.Context())
	if !ok {
		pkg.WriteError(w, http.StatusUnauthorized, string(pkg.CodeUnauthorized), "not authenticated", nil)
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	// YK-017: ChangePassword rotates all sessions and returns a fresh token
	// for the current client, so every other/stolen session is revoked while
	// this client stays signed in.
	newToken, err := h.svc.ChangePassword(r.Context(), actor.UserID, req.CurrentPassword, req.NewPassword)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	// Drop the old session from the cache; adopt the new one for this client.
	if raw := middleware.BearerToken(r); raw != "" {
		middleware.InvalidateRawToken(raw)
	} else if cookie, cerr := r.Cookie(h.cfg.Name); cerr == nil {
		middleware.InvalidateRawToken(cookie.Value)
	}
	if newToken != "" {
		middleware.SetSessionCookie(w, r, h.cfg, newToken)
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"changed": true}, nil)
}

// ResendVerification — POST /auth/verify-email/request {email}
func (h *AuthHandler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if err := h.svc.RequestEmailVerification(r.Context(), req.Email, h.siteURL); err != nil {
		WriteAppError(w, err)
		return
	}
	// Always 200 (never reveal account existence).
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"sent": true}, nil)
}

// ConfirmVerification — POST /auth/verify-email/confirm {token}
func (h *AuthHandler) ConfirmVerification(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	user, err := h.svc.VerifyEmail(r.Context(), req.Token)
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"verified": true, "status": string(user.Status),
	}, nil)
}

// RequestPasswordReset — POST /auth/password-reset/request {email}
func (h *AuthHandler) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if err := h.svc.RequestPasswordReset(r.Context(), req.Email, h.siteURL); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"sent": true}, nil)
}

// ConfirmPasswordReset — POST /auth/password-reset/confirm {token, new_password}
func (h *AuthHandler) ConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if err := h.svc.ResetPassword(r.Context(), req.Token, req.NewPassword); err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{"reset": true}, nil)
}

// MobileLogin — POST /auth/login/mobile — same credential flow as /auth/login
// but returns the raw session token in the body (native apps store it in the
// OS keychain; no cookie required).
func (h *AuthHandler) MobileLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	res, err := h.svc.Login(r.Context(), req.Email, req.Password, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	if res.MFARequired {
		pkg.WriteSuccess(w, http.StatusOK, map[string]any{
			"mfa_required": true,
			"email":        res.User.Email,
			"user":         toUserResponse(res.User, res.Roles),
		}, nil)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"token": res.Token,
		"user":  toUserResponse(res.User, res.Roles),
	}, nil)
}

// MobileLoginCodeConfirm — POST /auth/login-code/mobile/confirm — 6-digit
// code sign-in that returns the raw session token for native apps.
func (h *AuthHandler) MobileLoginCodeConfirm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.svc.ConfirmLoginCode(r.Context(), req.Email, req.Code, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"token": token,
		"user":  toUserResponse(user, roles),
	}, nil)
}

// GoogleExchange — POST /auth/google/exchange {code, state} — server-to-server
// exchange that returns the raw session token + user (used by the Next.js
// callback route so the session cookie lands on the APP host, not the API).
func (h *AuthHandler) GoogleExchange(w http.ResponseWriter, r *http.Request) {
	if h.google == nil || !h.google.Enabled() {
		WriteAppError(w, pkg.Conflict("google auth is not configured"))
		return
	}
	var req struct {
		Code  string `json:"code"`
		State string `json:"state"`
		// Sent by the web callback route. The redirect URI actually used is
		// the server-configured one; this is accepted so the strict decoder
		// does not reject the request, and is never trusted.
		RedirectURI string `json:"redirect_uri"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		WriteAppError(w, err)
		return
	}
	if req.Code == "" || req.State == "" {
		WriteAppError(w, pkg.BadRequest("missing code or state", nil))
		return
	}
	ip := clientIP(r)
	token, user, roles, err := h.google.ExchangeCode(r.Context(), req.Code, req.State, ip, r.UserAgent())
	if err != nil {
		WriteAppError(w, err)
		return
	}
	pkg.WriteSuccess(w, http.StatusOK, map[string]any{
		"token": token,
		"user":  toUserResponseFull(user, roles),
	}, nil)
}
