package service

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/identity"
)

// preHijackGrace — how long after registration a password set at sign-up is
// still trusted when the address is first proven by another channel.
const preHijackGrace = time.Hour

// activateProvenAccount is called the first time an address is PROVEN to
// belong to the person signing in (emailed code, Google, College SSO) for an
// account whose email was never verified.
//
// Registration only needs an email and a password, and does not prove the
// registrant owns the address. So an attacker can pre-register a victim's
// address with a password they know and wait: when the real owner later
// signs in by code or SSO the account becomes ACTIVE with the attacker's
// password still valid ("pre-hijacking"). To close that, an unverified
// account that was not created moments ago has its password replaced with an
// unusable one and every session and outstanding token revoked before it is
// activated. A genuine user who is simply finishing sign-up (inside the
// grace window) keeps the password they just chose.
func (s *AuthService) activateProvenAccount(ctx context.Context, user *identity.User) error {
	if user.EmailVerifiedAt != nil {
		return nil
	}
	now := s.now().UTC()
	stale := user.CreatedAt.IsZero() || now.Sub(user.CreatedAt) > preHijackGrace
	if stale {
		raw, _, err := newSessionToken()
		if err != nil {
			return err
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(raw), bcryptCost)
		if err != nil {
			return err
		}
		user.PasswordHash = string(hash)
	}
	user.EmailVerifiedAt = &now
	if user.Status == identity.UserStatusPending {
		user.Status = identity.UserStatusActive
	}
	if err := s.users.Update(ctx, user); err != nil {
		return err
	}
	if stale {
		if err := s.sessions.RevokeAllForUser(ctx, user.ID); err != nil {
			return err
		}
		_ = s.tokens.InvalidateAllForUser(ctx, user.ID, identity.TokenPasswordReset)
		_ = s.audit.LogStateChange(ctx, &user.ID, identity.AuditUpdate, "user", &user.ID, nil,
			map[string]any{"event": "unverified_credentials_reset_on_proof"}, nil, nil)
	}
	return nil
}

// refuseFederatedAdmin — platform admins must authenticate with password +
// MFA. Code-only and federated (Google / College) sign-in are single-factor
// and depend on a third party's view of who owns an email address, so they
// can never mint an admin session.
func (s *AuthService) refuseFederatedAdmin(ctx context.Context, user *identity.User) error {
	roleList, err := s.roles.RolesForUser(ctx, user.ID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(roleList))
	for _, r := range roleList {
		names = append(names, r.Name)
	}
	if requiresMFA(names) {
		return fmt.Errorf("%w: administrator accounts must sign in with their password", domain.ErrForbidden)
	}
	return nil
}
