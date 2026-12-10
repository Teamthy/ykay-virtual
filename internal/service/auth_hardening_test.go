package service

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"ykay-virtual/internal/domain"
	"ykay-virtual/internal/domain/identity"
	"ykay-virtual/internal/domain/plus"
)

var codeRe = regexp.MustCompile(`font-family:monospace;">([0-9]{6})</span>`)

func activeUser(t *testing.T, env *authEnv, email string, roles ...string) *identity.User {
	t.Helper()
	ctx := context.Background()
	_, err := env.svc.Register(ctx, RegisterInput{Email: email, Password: "password123", Roles: []string{"PARENT"}})
	require.NoError(t, err)
	activateUser(t, env, email)
	u, err := env.store.Users.FindByEmail(ctx, email)
	require.NoError(t, err)
	for _, name := range roles {
		role, rerr := env.store.Roles.FindByName(ctx, name)
		require.NoError(t, rerr)
		require.NoError(t, env.store.Roles.AssignToUser(ctx, u.ID, role.ID))
	}
	return u
}

// A 6-digit code must not be guessable: after 5 wrong codes the outstanding
// code is dead and even the CORRECT one is refused.
func TestLoginCode_GuessLockout(t *testing.T) {
	env, mail := newAuthEnvWithTokens(t)
	ctx := context.Background()
	activeUser(t, env, "guess@example.com")
	mail.sent = nil
	require.NoError(t, env.svc.RequestLoginCode(ctx, "guess@example.com"))
	code := codeRe.FindStringSubmatch(mail.sent[0].body)[1]
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < loginFailThreshold; i++ {
		_, _, _, err := env.svc.ConfirmLoginCode(ctx, "guess@example.com", wrong, "1.1.1.1", "t")
		require.Error(t, err)
	}
	_, _, _, err := env.svc.ConfirmLoginCode(ctx, "guess@example.com", code, "1.1.1.1", "t")
	assert.ErrorIs(t, err, domain.ErrTooManyRequests, "the real code must be refused once the guess budget is spent")

	// And no fresh code is issued while locked.
	mail.sent = nil
	require.NoError(t, env.svc.RequestLoginCode(ctx, "guess@example.com"))
	assert.Len(t, mail.sent, 0)
}

// An emailed code is one factor; it must never produce an admin session.
func TestLoginCode_RefusedForAdmins(t *testing.T) {
	env, mail := newAuthEnvWithTokens(t)
	ctx := context.Background()
	activeUser(t, env, "boss@example.com", "SUPER_ADMIN")
	mail.sent = nil
	require.NoError(t, env.svc.RequestLoginCode(ctx, "boss@example.com"))
	require.Len(t, mail.sent, 1)
	code := codeRe.FindStringSubmatch(mail.sent[0].body)[1]
	_, _, _, err := env.svc.ConfirmLoginCode(ctx, "boss@example.com", code, "1.1.1.1", "t")
	assert.ErrorIs(t, err, domain.ErrForbidden)
}

// Pre-hijack: an attacker registers the victim's address with a known
// password; when the victim later proves ownership by code, that password
// must stop working.
func TestLoginCode_PreRegisteredPasswordIsDiscarded(t *testing.T) {
	env, mail := newAuthEnvWithTokens(t)
	ctx := context.Background()
	_, err := env.svc.Register(ctx, RegisterInput{Email: "victim@example.com", Password: "attacker-knows-1", Roles: []string{"PARENT"}})
	require.NoError(t, err)
	// The victim shows up a day later.
	start := env.svc.now()
	env.svc.now = func() time.Time { return start.Add(24 * time.Hour) }
	mail.sent = nil
	require.NoError(t, env.svc.RequestLoginCode(ctx, "victim@example.com"))
	code := codeRe.FindStringSubmatch(mail.sent[0].body)[1]
	_, user, _, err := env.svc.ConfirmLoginCode(ctx, "victim@example.com", code, "1.1.1.1", "t")
	require.NoError(t, err)
	assert.Equal(t, identity.UserStatusActive, user.Status)

	_, err = env.svc.Login(ctx, "victim@example.com", "attacker-knows-1", "9.9.9.9", "t")
	assert.Error(t, err, "the planted password must no longer log in")
}

// …while a genuine user finishing sign-up straight away keeps their password.
func TestLoginCode_FreshSignupKeepsPassword(t *testing.T) {
	env, mail := newAuthEnvWithTokens(t)
	ctx := context.Background()
	_, err := env.svc.Register(ctx, RegisterInput{Email: "fresh@example.com", Password: "my-own-pass-1", Roles: []string{"PARENT"}})
	require.NoError(t, err)
	mail.sent = nil
	require.NoError(t, env.svc.RequestLoginCode(ctx, "fresh@example.com"))
	code := codeRe.FindStringSubmatch(mail.sent[0].body)[1]
	_, _, _, err = env.svc.ConfirmLoginCode(ctx, "fresh@example.com", code, "1.1.1.1", "t")
	require.NoError(t, err)
	res, err := env.svc.Login(ctx, "fresh@example.com", "my-own-pass-1", "1.1.1.1", "t")
	require.NoError(t, err)
	assert.NotEmpty(t, res.Token)
}

// The free trial: trial-length only, once per account, never a paid term.
func TestPlus_StartTrial_OnceAndTrialLengthOnly(t *testing.T) {
	ctx := context.Background()
	svc := newPlusSvc()
	user := uuid.New()

	sub, err := svc.StartTrial(ctx, user, plus.PlanPlus)
	require.NoError(t, err)
	assert.Equal(t, plus.SubTrial, sub.Status)
	assert.Equal(t, svc.now().UTC().AddDate(0, 0, 7), sub.EndsAt, "access ends with the trial, not a paid month")
	assert.False(t, sub.AutoRenew)

	_, err = svc.StartTrial(ctx, user, plus.PlanPlus)
	assert.ErrorIs(t, err, domain.ErrConflict, "second trial refused")
	_, err = svc.StartTrial(ctx, user, plus.PlanPlusFamily)
	assert.ErrorIs(t, err, domain.ErrConflict, "a different plan does not grant another trial")

	// Plans without a trial cannot be self-activated at all.
	_, err = svc.StartTrial(ctx, uuid.New(), plus.PlanPlusTeams)
	assert.ErrorIs(t, err, domain.ErrConflict)
}
