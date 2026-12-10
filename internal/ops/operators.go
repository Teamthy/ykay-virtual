package ops

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"unicode"

	"golang.org/x/crypto/bcrypt"
)

// BootstrapOperators creates the named platform admins from env on first
// boot. It is CREATE-ONLY: an account that already exists is left exactly as
// it is, so a password rotated in the app or a suspended/deleted operator
// survives restarts (OPERATOR_PASSWORD is an initial password, not a
// standing override). No-op when OPERATOR_PASSWORD (or
// SEED_OPERATOR_PASSWORD) is empty. Password is never logged.
//
//	OPERATOR_ACADEMIC_EMAIL  → ACADEMIC_ADMIN
//	OPERATOR_SUPER_EMAIL     → SUPER_ADMIN
//	OPERATOR_PASSWORD        → shared password (min 8, letter + number)
func BootstrapOperators(db *sql.DB) error {
	if db == nil {
		return nil
	}
	pw := firstEnv("OPERATOR_PASSWORD", "SEED_OPERATOR_PASSWORD")
	academic := strings.ToLower(firstEnv("OPERATOR_ACADEMIC_EMAIL", "SEED_ACADEMIC_EMAIL"))
	super := strings.ToLower(firstEnv("OPERATOR_SUPER_EMAIL", "SEED_SUPER_EMAIL"))
	if pw == "" || (academic == "" && super == "") {
		return nil
	}
	if err := ValidatePassword(pw); err != nil {
		return fmt.Errorf("operator bootstrap: %w", err)
	}
	created := 0
	for _, op := range []struct{ email, role string }{
		{academic, "ACADEMIC_ADMIN"},
		{super, "SUPER_ADMIN"},
	} {
		if op.email == "" {
			continue
		}
		ok, err := CreateUserIfAbsent(db, op.email, op.role, pw)
		if err != nil {
			return fmt.Errorf("operator bootstrap %s: %w", op.email, err)
		}
		if ok {
			created++
			slog.Info("ops: operator account created", "email", op.email, "role", op.role)
		} else {
			// Deliberately loud: an operator who expected OPERATOR_PASSWORD
			// to reset a login must know it did not.
			slog.Info("ops: operator account already exists — left untouched "+
				"(password, status and roles are NOT reset from env; use the admin console or cmd/seedusers to change them)",
				"email", op.email, "role", op.role)
		}
	}
	slog.Info("ops: operator bootstrap complete", "created", created)
	return nil
}

// CreateUserIfAbsent creates an ACTIVE, verified account with the given role
// ONLY when no account with that email exists. It reports whether it created
// one. An existing account is never modified — not its password, not its
// status, not its roles — and that includes soft-deleted accounts
// (deleted_at set): an operator who was deliberately removed or suspended
// must not be resurrected by the next deploy.
//
// The insert and the role grant share one transaction, so a failed role
// lookup cannot leave a role-less "admin" behind.
func CreateUserIfAbsent(db *sql.DB, email, role, password string) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))

	// Cheap pre-check first: avoids a cost-12 bcrypt on every boot once the
	// account exists (the common case), and covers soft-deleted rows, which
	// the partial unique index below does not see.
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = $1)`, email).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	// DO NOTHING (not DO UPDATE): if another instance booting at the same
	// time won the race, the row is theirs and we leave it alone.
	var id string
	err = tx.QueryRow(`
		INSERT INTO users (email, password_hash, status, timezone, email_verified_at, onboarded_at)
		VALUES ($1, $2, 'ACTIVE', 'Africa/Lagos', NOW(), NOW())
		ON CONFLICT (email) WHERE deleted_at IS NULL DO NOTHING
		RETURNING id::text`, email, string(hash)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	res, err := tx.Exec(`
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1::uuid, r.id FROM roles r WHERE r.name = $2
		ON CONFLICT (user_id, role_id) DO NOTHING`, id, role)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, fmt.Errorf("role %q not found in roles table (are migrations applied?)", role)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpsertUser creates the account or — if it already exists — RESETS its
// password and forces it ACTIVE. That is an explicit operator action: it is
// for the seed CLIs (cmd/seedusers, cmd/seedlms) only and must never run at
// boot (BootstrapOperators used to call it on every start, silently undoing
// password rotations and suspensions).

func UpsertUser(db *sql.DB, email, role, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return err
	}
	var id string
	err = db.QueryRow(`
		INSERT INTO users (email, password_hash, status, timezone, email_verified_at, onboarded_at)
		VALUES ($1, $2, 'ACTIVE', 'Africa/Lagos', NOW(), NOW())
		ON CONFLICT (email) WHERE deleted_at IS NULL
		DO UPDATE SET
			password_hash = EXCLUDED.password_hash,
			status = 'ACTIVE',
			deleted_at = NULL,
			email_verified_at = NOW(),
			onboarded_at = NOW()
		RETURNING id::text`, email, string(hash)).Scan(&id)
	if err != nil {
		return err
	}
	_, err = db.Exec(`
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1::uuid, r.id FROM roles r WHERE r.name = $2
		ON CONFLICT (user_id, role_id) DO NOTHING`, id, role)
	return err
}

func ValidatePassword(password string) error {
	if len(password) < 8 {
		return fmt.Errorf("password must be at least 8 characters")
	}
	if len(password) > 72 {
		return fmt.Errorf("password must be at most 72 characters")
	}
	var letter, digit bool
	for _, r := range password {
		if unicode.IsLetter(r) {
			letter = true
		}
		if unicode.IsDigit(r) {
			digit = true
		}
	}
	if !letter || !digit {
		return fmt.Errorf("password must contain a letter and a number")
	}
	return nil
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
