package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/notification"
)

// Magic-link login (phase 18): 6-digit code via email, 10-minute TTL,
// single-use, hashed at rest (sha256 of userID:code), anti-enumeration
// (request always succeeds for valid-looking emails), sessions created via
// the same path as password login.

const (
	loginCodeTTL    = 10 * time.Minute
	loginCodeLength = 6
)

// RequestLoginCode — emails a 6-digit sign-in code. Always returns nil for a
//
// syntactically valid email so the response does not reveal account existence.
func (s *AuthService) RequestLoginCode(ctx context.Context, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	user, err := s.users.FindByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil // anti-enumeration: pretend success
		}
		return err
	}
	if user.Status == identity.UserStatusSuspended || user.Status == identity.UserStatusDeleted {
		return nil // do not leak status
	}
	// PENDING accounts may receive a login code: entering it proves email
	// ownership and activates the account (ConfirmLoginCode). Password login
	// remains blocked until ACTIVE.

	if s.loginThrottleState(codeGuardKey(identity.TokenLoginCode, user.ID)) > 0 {
		return nil // locked after repeated wrong codes; do not leak or re-arm
	}

	code, err := generateLoginCode()
	if err != nil {
		return err
	}

	// One active code per user.
	_ = s.tokens.InvalidateAllForUser(ctx, user.ID, identity.TokenLoginCode)
	token := &identity.AuthToken{
		UserID:    user.ID,
		Purpose:   identity.TokenLoginCode,
		TokenHash: HashToken(fmt.Sprintf("%s:%s", user.ID, code)),
		ExpiresAt: s.now().UTC().Add(loginCodeTTL),
	}
	if err := s.tokens.Create(ctx, token); err != nil {
		return err
	}

	s.logOTP("login code for %s: %s (expires in 10 minutes)", user.Email, code)
	if s.email != nil {
		if err := s.sendEmail(ctx, user.Email, "Your YK-Virtual login code",
			notification.BrandEmail(
				"<h1 style=\"margin:0 0 12px;font-size:20px;color:#0A1F44;\">Your login code</h1>"+
					"<p style=\"margin:0 0 16px;\">Hi,</p>"+
					"<p style=\"margin:0 0 20px;\">Use this code to sign in to your YK-Virtual account. It expires in 10 minutes.</p>"+
					"<p style=\"margin:0 0 20px;text-align:center;\"><span style=\"display:inline-block;background:#E9F0FF;color:#0A1F44;font-size:30px;font-weight:800;letter-spacing:0.35em;padding:14px 22px;border-radius:12px;font-family:monospace;\">"+code+"</span></p>"+
					"<p style=\"margin:0 0 0;color:#8794AC;font-size:13px;\">If you didn't request this code, you can safely ignore this email.</p>")); err != nil {
			slog.Error("login code email failed", "to", user.Email, "error", err)
			// Typed: the API answers 503 EMAIL_UNAVAILABLE with a clear user
			// message instead of a bare 500, so onboarding surfaces "email
			// delivery is down, try shortly" instead of "internal server
			// error". The provider detail stays in the server log above.
			return fmt.Errorf("%w: we couldn't send your code right now - please try again in a few minutes", domain.ErrEmailDelivery)
		}
	}
	_ = s.audit.LogStateChange(ctx, &user.ID, identity.AuditLogin, "auth_token",
		nil, nil, map[string]any{"purpose": string(identity.TokenLoginCode)}, nil, nil)
	return nil
}

// ConfirmLoginCode — verifies the code, consumes it and starts a session
// (same session path as password login, including the audit trail).
func (s *AuthService) ConfirmLoginCode(ctx context.Context, email, code, ip, userAgent string) (string, *identity.User, []string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	code = strings.TrimSpace(code)
	user, err := s.users.FindByEmail(ctx, email)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%w: invalid login code", domain.ErrUnauthorized)
	}
	if user.Status == identity.UserStatusSuspended || user.Status == identity.UserStatusDeleted {
		return "", nil, nil, fmt.Errorf("%w: account is not active", domain.ErrForbidden)
	}

	// A 6-digit code is only safe with a hard cap on guesses. Without one, a
	// distributed client could walk the 10^6 space inside the 10-minute TTL
	// and take over any account by email alone.
	guardKey := codeGuardKey(identity.TokenLoginCode, user.ID)
	if remain := s.loginThrottleState(guardKey); remain > 0 {
		return "", nil, nil, fmt.Errorf("%w: too many incorrect codes - request a new code in %d minutes",
			domain.ErrTooManyRequests, int(remain.Minutes())+1)
	}

	// Platform admins must present password + MFA. An emailed code alone is a
	// single factor, so it can never mint an admin session.
	if err := s.refuseFederatedAdmin(ctx, user); err != nil {
		return "", nil, nil, err
	}

	t, err := s.tokens.FindByHash(ctx, HashToken(fmt.Sprintf("%s:%s", user.ID, code)))
	if err != nil || t.Purpose != identity.TokenLoginCode || t.UserID != user.ID {
		s.recordCodeFailure(ctx, guardKey, user.ID, identity.TokenLoginCode)
		return "", nil, nil, fmt.Errorf("%w: invalid login code", domain.ErrUnauthorized)
	}
	if t.IsConsumed() || s.now().UTC().After(t.ExpiresAt) {
		return "", nil, nil, fmt.Errorf("%w: login code expired", domain.ErrUnauthorized)
	}
	if err := s.tokens.Consume(ctx, t.ID); err != nil {
		return "", nil, nil, err
	}
	s.clearLoginFailures(guardKey)
	// A successful code sign-in proves email ownership: mark the address
	// verified and activate pending accounts (onboarding "verify email" step),
	// discarding credentials somebody else may have planted on it.
	if err := s.activateProvenAccount(ctx, user); err != nil {
		return "", nil, nil, err
	}
	return s.startSession(ctx, user, ip, userAgent, "login_code")
}

// startSession — shared session creation used by password login, login code
// and admin MFA confirmation.
func (s *AuthService) startSession(ctx context.Context, user *identity.User, ip, userAgent, auditMethod string) (string, *identity.User, []string, error) {
	raw, hash, err := newSessionToken()
	if err != nil {
		return "", nil, nil, err
	}
	now := s.now().UTC()
	session := &identity.Session{
		UserID:    user.ID,
		TokenHash: hash,
		IPAddress: &ip,
		UserAgent: &userAgent,
		ExpiresAt: now.Add(SessionTTL),
	}
	if err := s.sessions.Create(ctx, session); err != nil {
		return "", nil, nil, err
	}
	_ = s.users.UpdateLastLogin(ctx, user.ID, now)
	roleList, _ := s.roles.RolesForUser(ctx, user.ID)
	roles := make([]string, 0, len(roleList))
	for _, r := range roleList {
		roles = append(roles, r.Name)
	}
	_ = s.audit.LogStateChange(ctx, &user.ID, identity.AuditLogin, "session",
		&session.ID, nil, map[string]any{"email": user.Email, "ip": ip, "method": auditMethod}, nil, nil)
	return raw, user, roles, nil
}

func generateLoginCode() (string, error) {
	max := big.NewInt(int64(1e6))
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", loginCodeLength, n.Int64()), nil
}

// codeGuardKey namespaces the one-time-code guess counter away from the
// password-failure counter (a mistyped code must not lock password login).
func codeGuardKey(purpose identity.AuthTokenPurpose, userID uuid.UUID) string {
	return "code:" + string(purpose) + ":" + userID.String()
}

// recordCodeFailure counts a wrong one-time code. On reaching the threshold
// the outstanding code is revoked in the database (so the lock holds across
// API instances) and further attempts are refused for the lock duration.
func (s *AuthService) recordCodeFailure(ctx context.Context, key string, userID uuid.UUID, purpose identity.AuthTokenPurpose) {
	s.recordLoginFailure(key, time.Now())
	if s.loginThrottleState(key) > 0 {
		_ = s.tokens.InvalidateAllForUser(ctx, userID, purpose)
		_ = s.audit.LogStateChange(ctx, &userID, identity.AuditLogin, "auth_token",
			nil, nil, map[string]any{"purpose": string(purpose), "event": "code_guess_lockout"}, nil, nil)
	}
}
